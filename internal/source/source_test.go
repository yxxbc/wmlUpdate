package source

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/config"
	"github.com/yxxbc/wmlUpdate/internal/httpx"
	"github.com/yxxbc/wmlUpdate/internal/manifest"
	"github.com/yxxbc/wmlUpdate/internal/platform"
	"github.com/yxxbc/wmlUpdate/internal/release"
	"github.com/yxxbc/wmlUpdate/internal/sign"
)

func writeCfg(t *testing.T, dir, sourceJSON, securityJSON string) *config.Config {
	t.Helper()
	path := filepath.Join(dir, "updater.json")
	body := `{
	  "app_id": "com.example.source",
	  "channel": "stable",
	  "current_version": "1.0.0",
	  "source": ` + sourceJSON + `,
	  "install": {"type": "external"},
	  "state_dir": "state"` + securityJSON + `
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

func TestStaticSignedManifest(t *testing.T) {
	priv, pub, _ := sign.Generate()
	pubPEM, _ := sign.EncodePublicPEM(pub)
	dir := t.TempDir()
	pubPath := filepath.Join(dir, "key.pub")
	if err := os.WriteFile(pubPath, pubPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	m := &manifest.Manifest{
		SchemaVersion: 1, AppID: "com.example.source", Channel: "stable", Version: "2.0.0",
		PublishedAt: "2026-01-01T00:00:00Z", Notes: "release",
		Assets: []manifest.Asset{{Name: "app.zip", OS: "linux", Arch: "amd64", URL: "app.zip", SHA256: strings.Repeat("a", 64), Size: 10, Format: "zip"}},
	}
	raw, err := manifest.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	sig := sign.Sign(priv, raw)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_, _ = w.Write(raw)
		case "/manifest.json.sig":
			_, _ = w.Write([]byte(sig + "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	cfg := writeCfg(t, dir,
		`{"type":"static","manifest_url":"`+server.URL+`/manifest.json"}`,
		`,"security":{"public_key_file":"`+filepath.ToSlash(pubPath)+`"}`)
	client := httpx.NewClient(5*time.Second, httpx.Policy{AllowInsecure: true})
	p, err := New(cfg, client, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rel, err := p.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version.String() != "2.0.0" || len(rel.Assets) != 1 || rel.Assets[0].SHA256 != strings.Repeat("a", 64) {
		t.Fatalf("release = %+v", rel)
	}
}

func TestStaticRejectsTamperedManifest(t *testing.T) {
	priv, pub, _ := sign.Generate()
	pubPEM, _ := sign.EncodePublicPEM(pub)
	dir := t.TempDir()
	pubPath := filepath.Join(dir, "key.pub")
	_ = os.WriteFile(pubPath, pubPEM, 0o644)
	m := &manifest.Manifest{SchemaVersion: 1, AppID: "com.example.source", Channel: "stable", Version: "2.0.0",
		Assets: []manifest.Asset{{Name: "a.zip", URL: "a.zip", SHA256: strings.Repeat("a", 64)}}}
	raw, _ := manifest.Marshal(m)
	sig := sign.Sign(priv, raw)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/manifest.json" {
			_, _ = w.Write(append(raw[:len(raw)-2], []byte("x\n")...))
			return
		}
		_, _ = w.Write([]byte(sig + "\n"))
	}))
	defer server.Close()
	cfg := writeCfg(t, dir, `{"type":"static","manifest_url":"`+server.URL+`/manifest.json"}`,
		`,"security":{"public_key_file":"`+filepath.ToSlash(pubPath)+`"}`)
	client := httpx.NewClient(5*time.Second, httpx.Policy{AllowInsecure: true})
	p, _ := New(cfg, client, t.TempDir())
	if _, err := p.Fetch(context.Background()); err == nil {
		t.Fatal("tampered manifest was accepted")
	}
}

func TestGitHubReleaseSelectionAndChecksums(t *testing.T) {
	priv, pub, _ := sign.Generate()
	pubPEM, _ := sign.EncodePublicPEM(pub)
	dir := t.TempDir()
	pubPath := filepath.Join(dir, "key.pub")
	_ = os.WriteFile(pubPath, pubPEM, 0o644)
	digest := strings.Repeat("b", 64)
	sums := []byte(digest + "  app-linux-amd64.tar.gz\n")
	sumsSig := sign.Sign(priv, sums)

	relJSON := []map[string]any{
		{
			"tag_name": "v1.3.0-beta.1", "draft": false, "prerelease": true,
			"published_at": "2026-02-01T00:00:00Z",
			"assets": []map[string]any{
				{"id": 10, "name": "app-linux-amd64.tar.gz", "browser_download_url": "", "digest": "", "size": 100},
				{"id": 11, "name": "checksums.txt", "browser_download_url": "", "size": int64(len(sums))},
				{"id": 12, "name": "checksums.txt.sig", "browser_download_url": "", "size": int64(len(sumsSig))},
			},
		},
		{
			"tag_name": "v1.2.0", "draft": false, "prerelease": false,
			"published_at": "2026-01-01T00:00:00Z",
			"assets": []map[string]any{
				{"id": 1, "name": "app-linux-amd64.tar.gz", "browser_download_url": "", "digest": "", "size": 100},
				{"id": 2, "name": "checksums.txt", "browser_download_url": "", "size": int64(len(sums))},
				{"id": 3, "name": "checksums.txt.sig", "browser_download_url": "", "size": int64(len(sumsSig))},
			},
		},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/acme/app/releases":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(relJSON)
		case r.URL.Path == "/checksums.txt":
			_, _ = w.Write(sums)
		case r.URL.Path == "/checksums.txt.sig":
			_, _ = w.Write([]byte(sumsSig))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	// Fill in browser URLs now that the test server address is known.
	for _, rel := range relJSON {
		for _, a := range rel["assets"].([]map[string]any) {
			name := a["name"].(string)
			if name == "app-linux-amd64.tar.gz" {
				a["browser_download_url"] = server.URL + "/" + name
			} else {
				a["browser_download_url"] = server.URL + "/" + name
			}
		}
	}
	cfg := writeCfg(t, dir,
		`{"type":"github","owner":"acme","repo":"app","api_base":"`+server.URL+`"}`,
		`,"security":{"public_key_file":"`+filepath.ToSlash(pubPath)+`"}`)
	client := httpx.NewClient(5*time.Second, httpx.Policy{AllowInsecure: true})
	p, err := New(cfg, client, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rel, err := p.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version.String() != "1.2.0" {
		t.Fatalf("stable version = %s", rel.Version)
	}
	if rel.Assets[0].SHA256 != digest {
		t.Fatalf("checksum = %q, want %q", rel.Assets[0].SHA256, digest)
	}

	cfg.Source.IncludePrerelease = true
	p2, _ := New(cfg, client, t.TempDir())
	rel, err = p2.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version.String() != "1.3.0-beta.1" {
		t.Fatalf("prerelease version = %s", rel.Version)
	}
}

func TestGitHubRejectsBadChecksumsSignature(t *testing.T) {
	_, pub, _ := sign.Generate()
	pubPEM, _ := sign.EncodePublicPEM(pub)
	dir := t.TempDir()
	pubPath := filepath.Join(dir, "key.pub")
	_ = os.WriteFile(pubPath, pubPEM, 0o644)
	var baseURL string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/releases" {
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"tag_name": "v1.2.0", "published_at": "2026-01-01T00:00:00Z",
				"assets": []map[string]any{
					{"id": 1, "name": "app.zip", "browser_download_url": baseURL + "/app.zip", "digest": "sha256:" + strings.Repeat("c", 64)},
					{"id": 2, "name": "checksums.txt", "browser_download_url": baseURL + "/checksums.txt"},
					{"id": 3, "name": "checksums.txt.sig", "browser_download_url": baseURL + "/checksums.txt.sig"},
				},
			}})
			return
		}
		if r.URL.Path == "/checksums.txt" {
			_, _ = w.Write([]byte(strings.Repeat("c", 64) + "  app.zip\n"))
			return
		}
		_, _ = w.Write([]byte("not a signature"))
	}))
	defer server.Close()
	baseURL = server.URL
	cfg := writeCfg(t, dir, `{"type":"github","owner":"acme","repo":"app","api_base":"`+server.URL+`"}`,
		`,"security":{"public_key_file":"`+filepath.ToSlash(pubPath)+`"}`)
	client := httpx.NewClient(5*time.Second, httpx.Policy{AllowInsecure: true})
	p, _ := New(cfg, client, t.TempDir())
	if _, err := p.Fetch(context.Background()); err == nil {
		t.Fatal("bad checksum signature was accepted")
	}
}

func TestChainFallsThroughToNextSource(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer bad.Close()
	m := &manifest.Manifest{
		SchemaVersion: 1, AppID: "com.example.source", Channel: "stable", Version: "3.0.0",
		Assets: []manifest.Asset{{Name: "app.zip", OS: platform.Current().OS, Arch: platform.Current().Arch, URL: "app.zip", SHA256: strings.Repeat("a", 64), Format: "zip"}},
	}
	raw, _ := manifest.Marshal(m)
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(raw)
	}))
	defer good.Close()
	dir := t.TempDir()
	cfg := writeCfg(t, dir,
		`{"type":"chain","sources":[`+
			`{"type":"static","manifest_url":"`+bad.URL+`/manifest.json"},`+
			`{"type":"static","manifest_url":"`+good.URL+`/manifest.json","asset_mirrors":["https://mirror.example/{version}/{asset}"]}`+
			`]}`,
		"")
	client := httpx.NewClient(5*time.Second, httpx.Policy{AllowInsecure: true})
	p, err := New(cfg, client, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rel, err := p.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version.String() != "3.0.0" || rel.Source != "static" {
		t.Fatalf("release = %+v", rel)
	}
	if len(rel.Assets) != 1 || len(rel.Assets[0].FallbackURLs) == 0 {
		t.Fatalf("asset mirrors not applied: %+v", rel.Assets)
	}
}

func TestStaticManifestURLsFallback(t *testing.T) {
	m := &manifest.Manifest{
		SchemaVersion: 1, AppID: "com.example.source", Channel: "stable", Version: "4.0.0",
		Assets: []manifest.Asset{{Name: "app.zip", OS: platform.Current().OS, Arch: platform.Current().Arch, URL: "app.zip", SHA256: strings.Repeat("b", 64), Format: "zip"}},
	}
	raw, _ := manifest.Marshal(m)
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stable/manifest.json" {
			_, _ = w.Write(raw)
			return
		}
		http.NotFound(w, r)
	}))
	defer good.Close()
	dir := t.TempDir()
	cfg := writeCfg(t, dir,
		`{"type":"static","manifest_urls":["`+bad.URL+`/stable/manifest.json","`+good.URL+`/stable/manifest.json"]}`,
		"")
	client := httpx.NewClient(5*time.Second, httpx.Policy{AllowInsecure: true})
	p, err := New(cfg, client, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rel, err := p.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rel.Version.String() != "4.0.0" {
		t.Fatalf("version = %s", rel.Version)
	}
	// Relative asset URLs should be resolvable through both manifest mirrors.
	if len(rel.Assets[0].FallbackURLs) == 0 {
		t.Fatalf("no asset mirror URLs: %+v", rel.Assets[0])
	}
}

// stalledBody writes a partial JSON body and then waits for the client to
// cancel, modelling a mirror that trickles bytes instead of failing cleanly.
func stalledBody(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"schema_version":`))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}
}

func TestStaticStalledMirrorFallsThrough(t *testing.T) {
	m := &manifest.Manifest{
		SchemaVersion: 1, AppID: "com.example.source", Channel: "stable", Version: "5.0.0",
		Assets: []manifest.Asset{{Name: "app.zip", URL: "app.zip", SHA256: strings.Repeat("c", 64)}},
	}
	raw, _ := manifest.Marshal(m)
	stalled := httptest.NewServer(stalledBody(t))
	defer stalled.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(raw)
	}))
	defer good.Close()

	dir := t.TempDir()
	cfg := writeCfg(t, dir,
		`{"type":"static","manifest_urls":["`+stalled.URL+`/manifest.json","`+good.URL+`/manifest.json"]}`,
		"")
	p, err := New(cfg, httpx.NewClient(30*time.Second, httpx.Policy{AllowInsecure: true}), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p.(*staticProvider).discovery = 150 * time.Millisecond
	start := time.Now()
	rel, err := p.Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if rel.Version.String() != "5.0.0" {
		t.Fatalf("version = %s", rel.Version)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("stalled mirror held discovery for %s", elapsed)
	}
}

func TestGitHubDiscoveryBounded(t *testing.T) {
	stalled := httptest.NewServer(stalledBody(t))
	defer stalled.Close()
	dir := t.TempDir()
	cfg := writeCfg(t, dir,
		`{"type":"github","owner":"acme","repo":"app","api_base":"`+stalled.URL+`"}`,
		"")
	p, err := New(cfg, httpx.NewClient(30*time.Second, httpx.Policy{AllowInsecure: true}), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p.(*githubProvider).discovery = 150 * time.Millisecond
	start := time.Now()
	if _, err := p.Fetch(context.Background()); err == nil {
		t.Fatal("stalled GitHub listing was accepted")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("stalled listing held discovery for %s", elapsed)
	}
}

func TestStaticSignedManifestFetchesSignatureConcurrently(t *testing.T) {
	priv, pub, _ := sign.Generate()
	pubPEM, _ := sign.EncodePublicPEM(pub)
	dir := t.TempDir()
	pubPath := filepath.Join(dir, "key.pub")
	if err := os.WriteFile(pubPath, pubPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	m := &manifest.Manifest{
		SchemaVersion: 1, AppID: "com.example.source", Channel: "stable", Version: "2.1.0",
		Assets: []manifest.Asset{{Name: "app.zip", URL: "app.zip", SHA256: strings.Repeat("d", 64)}},
	}
	raw, err := manifest.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	sig := sign.Sign(priv, raw)

	reached := make(chan string, 2)
	gate := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case reached <- r.URL.Path:
		case <-r.Context().Done():
			return
		}
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
		switch r.URL.Path {
		case "/manifest.json":
			_, _ = w.Write(raw)
		case "/manifest.json.sig":
			_, _ = w.Write([]byte(sig))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cfg := writeCfg(t, dir,
		`{"type":"static","manifest_url":"`+server.URL+`/manifest.json"}`,
		`, "security": {"public_key_file": "`+filepath.ToSlash(pubPath)+`"}`)
	p, err := New(cfg, httpx.NewClient(10*time.Second, httpx.Policy{AllowInsecure: true}), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	type fetched struct {
		rel *release.Release
		err error
	}
	done := make(chan fetched, 1)
	go func() {
		rel, err := p.Fetch(context.Background())
		done <- fetched{rel, err}
	}()

	seen := map[string]bool{}
	for len(seen) < 2 {
		select {
		case path := <-reached:
			seen[path] = true
		case <-time.After(5 * time.Second):
			t.Fatalf("only %v were requested before the gate; manifest and signature are sequential", seen)
		}
	}
	close(gate)
	result := <-done
	if result.err != nil {
		t.Fatal(result.err)
	}
	if result.rel.Version.String() != "2.1.0" {
		t.Fatalf("version = %s", result.rel.Version)
	}
}

func TestGitHubReleaseChannels(t *testing.T) {
	releases := []ghRelease{
		{TagName: "v99.0.0", Draft: true},
		{TagName: "v90.0.0-rc.01"},
		{TagName: "v4.0.0-preview.10"},
		{TagName: "v4.0.0-preview.2"},
		{TagName: "v3.0.0", Prerelease: true},
		{TagName: "v2.0.0+build.01"},
		{TagName: "v2.0.0-rc.1"},
		{TagName: "v1.9.9"},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(releases)
	}))
	defer server.Close()
	for _, tc := range []struct {
		channel string
		optIn   bool
		want    string
		pre     bool
	}{
		{"stable", false, "2.0.0+build.01", false},
		{"stable", true, "4.0.0-preview.10", true},
		{"preview", false, "4.0.0-preview.10", true},
		{"beta", false, "4.0.0-preview.10", true},
	} {
		t.Run(tc.channel+"/"+tc.want, func(t *testing.T) {
			cfg := writeCfg(t, t.TempDir(), `{"type":"github","owner":"acme","repo":"app","api_base":"`+server.URL+`"}`, "")
			cfg.Channel = tc.channel
			cfg.Source.IncludePrerelease = tc.optIn
			p, err := New(cfg, server.Client(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			rel, err := p.Fetch(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if rel.Version.String() != tc.want || rel.Prerelease != tc.pre {
				t.Fatalf("unexpected release: %+v", rel)
			}
		})
	}
}
