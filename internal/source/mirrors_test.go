package source

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/config"
	"github.com/yxxbc/wmlUpdate/internal/httpx"
	"github.com/yxxbc/wmlUpdate/internal/manifest"
	"github.com/yxxbc/wmlUpdate/internal/release"
	"github.com/yxxbc/wmlUpdate/internal/version"
)

func mirrorManifest(t *testing.T, version string) []byte {
	t.Helper()
	raw, err := manifest.Marshal(&manifest.Manifest{
		SchemaVersion: 1,
		AppID:         "com.example.source",
		Channel:       "stable",
		Version:       version,
		PublishedAt:   "2026-01-01T00:00:00Z",
		Assets: []manifest.Asset{{
			Name: "app.zip", OS: "linux", Arch: "amd64", URL: "app.zip",
			SHA256: strings.Repeat("a", 64), Size: 10, Format: "zip",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func mirrorServer(t *testing.T, version string, failing *atomic.Bool, calls *atomic.Int32) *httptest.Server {
	t.Helper()
	raw := mirrorManifest(t, version)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		if failing != nil && failing.Load() {
			http.Error(w, "mirror unavailable", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Path != "/manifest.json" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(raw)
	}))
}

func writeMirrorConfig(t *testing.T, sourceJSON string) *config.Config {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "updater.json")
	body := `{
	  "app_id": "com.example.source",
	  "channel": "stable",
	  "current_version": "1.0.0",
	  "source": ` + sourceJSON + `,
	  "install": {"type": "external"},
	  "download": {"retries": 0},
	  "state_dir": "state"
	}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func mirrorConfigFor(t *testing.T, servers ...string) *config.Config {
	t.Helper()
	var sources []string
	for _, server := range servers {
		sources = append(sources, `{"type":"static","manifest_url":"`+server+`/manifest.json"}`)
	}
	return writeMirrorConfig(t, `{"type":"mirrors","sources":[`+strings.Join(sources, ",")+`]}`)
}

func readMirrorHealth(t *testing.T, cacheDir string) mirrorHealthFile {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cacheDir, mirrorHealthFileName))
	if err != nil {
		t.Fatal(err)
	}
	var file mirrorHealthFile
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestMirrorsMigrateAfterFailure(t *testing.T) {
	var firstFailing atomic.Bool
	var firstCalls, secondCalls atomic.Int32
	first := mirrorServer(t, "2.0.0", &firstFailing, &firstCalls)
	defer first.Close()
	second := mirrorServer(t, "2.0.0", nil, &secondCalls)
	defer second.Close()
	firstFailing.Store(true)

	cfg := mirrorConfigFor(t, first.URL, second.URL)
	cacheDir := t.TempDir()
	client := httpx.NewClient(5*time.Second, httpx.Policy{AllowInsecure: true})
	provider, err := New(cfg, client, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := provider.Fetch(context.Background())
	if err != nil {
		t.Fatalf("first Fetch: %v", err)
	}
	firstAttempts := firstCalls.Load()
	if rel.Version.String() != "2.0.0" || firstAttempts == 0 || secondCalls.Load() != 1 {
		t.Fatalf("first fetch version=%s calls=%d/%d", rel.Version, firstAttempts, secondCalls.Load())
	}
	health := readMirrorHealth(t, cacheDir)
	if len(health.Mirrors) != 2 {
		t.Fatalf("health entries = %+v", health.Mirrors)
	}
	// The failing first mirror should have a lower score than the second.
	var firstState, secondState mirrorHealthEntry
	for key, state := range health.Mirrors {
		if strings.Contains(state.Label, "127.0.0.1") {
			if state.Failures > 0 {
				firstState = state
			} else {
				secondState = state
			}
		}
		_ = key
	}
	if firstState.Failures == 0 || firstState.Score >= secondState.Score {
		t.Fatalf("health state = %+v", health.Mirrors)
	}

	// A later check should start with the healthy mirror and not touch the
	// failing one again while it is unhealthy.
	provider2, err := New(cfg, client, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider2.Fetch(context.Background()); err != nil {
		t.Fatalf("second Fetch: %v", err)
	}
	if firstCalls.Load() != firstAttempts {
		t.Fatalf("failing mirror was retried without recovery: calls=%d, want %d", firstCalls.Load(), firstAttempts)
	}
	if secondCalls.Load() != 2 {
		t.Fatalf("healthy mirror calls = %d, want 2", secondCalls.Load())
	}
}

func TestMirrorsCooldownProbeRecovers(t *testing.T) {
	var failing atomic.Bool
	var calls atomic.Int32
	server := mirrorServer(t, "2.0.0", &failing, &calls)
	defer server.Close()
	failing.Store(true)
	cfg := writeMirrorConfig(t, `{"type":"mirrors","health":{"failure_threshold":1,"cooldown":"1h"},"sources":[{"type":"static","manifest_url":"`+server.URL+`/manifest.json"}]}`)
	client := httpx.NewClient(5*time.Second, httpx.Policy{AllowInsecure: true})
	provider, err := New(cfg, client, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := provider.(*mirrorsProvider)
	base := time.Unix(1_800_000_000, 0)
	p.now = func() time.Time { return base }
	if _, err := p.Fetch(context.Background()); err == nil {
		t.Fatal("failing mirror unexpectedly succeeded")
	}
	firstAttempts := calls.Load()
	if firstAttempts == 0 {
		t.Fatal("mirror was not attempted")
	}
	failing.Store(false)
	// A single-mirror pool has no eligible alternative; it probes the cooling
	// mirror instead of reporting a permanent outage.
	rel, err := p.Fetch(context.Background())
	if err != nil {
		t.Fatalf("probe Fetch: %v", err)
	}
	if rel.Version.String() != "2.0.0" || calls.Load() <= firstAttempts {
		t.Fatalf("probe version=%s calls=%d", rel.Version, calls.Load())
	}
	states := p.health.snapshot(p.entries)
	state := states[p.entries[0].key]
	if state.Failures != 0 || !state.CooldownUntil.IsZero() || state.Score != 95 {
		t.Fatalf("recovered state = %+v", state)
	}
}

func TestMirrorsFallbackReleases(t *testing.T) {
	var calls1, calls2 atomic.Int32
	one := mirrorServer(t, "2.0.0", nil, &calls1)
	defer one.Close()
	two := mirrorServer(t, "2.0.0", nil, &calls2)
	defer two.Close()
	cfg := mirrorConfigFor(t, one.URL, two.URL)
	client := httpx.NewClient(5*time.Second, httpx.Policy{AllowInsecure: true})
	provider, err := New(cfg, client, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fallback := provider.(FallbackProvider)
	target, err := version.Parse("2.0.0")
	if err != nil {
		t.Fatal(err)
	}
	rels, err := fallback.FallbackReleases(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 2 || calls1.Load() != 1 || calls2.Load() != 1 {
		t.Fatalf("fallback releases=%d calls=%d/%d", len(rels), calls1.Load(), calls2.Load())
	}
}

type noReleaseProvider struct{}

func (noReleaseProvider) Name() string { return "fake" }
func (noReleaseProvider) Fetch(context.Context) (*release.Release, error) {
	return nil, ErrNoRelease
}

func TestMirrorsNoReleaseIsNotAHostFailure(t *testing.T) {
	p := &mirrorsProvider{
		base:   base{cfg: &config.Config{}},
		health: newMirrorHealthStore(""),
		entries: []mirrorEntry{{
			provider: noReleaseProvider{}, key: "mirror-key", label: "fake mirror", order: 0,
		}},
		now: func() time.Time { return time.Unix(1_800_000_000, 0) },
	}
	_, err := p.Fetch(context.Background())
	if !errors.Is(err, ErrNoRelease) {
		t.Fatalf("Fetch error = %v, want ErrNoRelease", err)
	}
	state := p.health.snapshot(p.entries)[p.entries[0].key]
	if state.Failures != 0 || state.Score != mirrorInitialScore || !state.CooldownUntil.IsZero() {
		t.Fatalf("no-release health state = %+v", state)
	}
}

func TestMirrorsHalfOpenProbeRecovers(t *testing.T) {
	var firstFailing atomic.Bool
	var firstCalls, secondCalls atomic.Int32
	first := mirrorServer(t, "2.0.0", &firstFailing, &firstCalls)
	defer first.Close()
	second := mirrorServer(t, "2.0.0", nil, &secondCalls)
	defer second.Close()
	firstFailing.Store(true)
	cfg := writeMirrorConfig(t, `{"type":"mirrors","health":{"failure_threshold":1,"cooldown":"1h"},"sources":[{"type":"static","manifest_url":"`+first.URL+`/manifest.json"},{"type":"static","manifest_url":"`+second.URL+`/manifest.json"}]}`)
	client := httpx.NewClient(5*time.Second, httpx.Policy{AllowInsecure: true})
	provider, err := New(cfg, client, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := provider.(*mirrorsProvider)
	base := time.Unix(1_800_000_000, 0)
	p.now = func() time.Time { return base }
	if _, err := p.Fetch(context.Background()); err != nil {
		t.Fatalf("first Fetch: %v", err)
	}
	firstAttempts := firstCalls.Load()
	firstFailing.Store(false)
	p.now = func() time.Time { return base.Add(2 * time.Hour) }
	if _, err := p.Fetch(context.Background()); err != nil {
		t.Fatalf("probe Fetch: %v", err)
	}
	if firstCalls.Load() <= firstAttempts {
		t.Fatalf("half-open mirror was not probed: calls=%d -> %d", firstAttempts, firstCalls.Load())
	}
	state := p.health.snapshot(p.entries)[p.entries[0].key]
	if state.Failures != 0 || !state.CooldownUntil.IsZero() {
		t.Fatalf("half-open recovery state = %+v", state)
	}
}

func TestMirrorsCorruptHealthCacheIsIgnored(t *testing.T) {
	server := mirrorServer(t, "2.0.0", nil, nil)
	defer server.Close()
	cfg := mirrorConfigFor(t, server.URL)
	cacheDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(cacheDir, mirrorHealthFileName), []byte(`{"schema_version":`), 0o600); err != nil {
		t.Fatal(err)
	}
	client := httpx.NewClient(5*time.Second, httpx.Policy{AllowInsecure: true})
	provider, err := New(cfg, client, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Fetch(context.Background()); err != nil {
		t.Fatalf("Fetch with corrupt health cache: %v", err)
	}
	health := readMirrorHealth(t, cacheDir)
	if len(health.Mirrors) != 1 {
		t.Fatalf("health was not rewritten: %+v", health)
	}
}
