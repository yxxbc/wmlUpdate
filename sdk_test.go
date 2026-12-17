package wmlupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/archive"
	"github.com/yxxbc/wmlUpdate/internal/manifest"
	"github.com/yxxbc/wmlUpdate/internal/platform"
)

func sdkFixture(t testing.TB) (string, string, *httptest.Server, []byte) {
	t.Helper()
	root := t.TempDir()
	target := filepath.Join(root, "app")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "app"), []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	build := filepath.Join(root, "build")
	if err := os.MkdirAll(build, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(build, "app"), []byte("v2"), 0o755); err != nil {
		t.Fatal(err)
	}
	zipPath := filepath.Join(root, "app.zip")
	if err := archive.Create(build, zipPath, "zip"); err != nil {
		t.Fatal(err)
	}
	zipBytes, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(zipBytes)
	p := platform.Current()
	m := &manifest.Manifest{
		SchemaVersion: manifest.SchemaVersion,
		AppID:         "com.example.sdk",
		Channel:       "stable",
		Version:       "2.0.0",
		PublishedAt:   time.Now().UTC().Format(time.RFC3339),
		Assets: []manifest.Asset{{
			Name: "app.zip", OS: p.OS, Arch: p.Arch, URL: "app.zip",
			SHA256: hex.EncodeToString(sum[:]), Size: int64(len(zipBytes)), Format: "zip",
		}},
	}
	raw, err := manifest.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_, _ = w.Write(raw)
		case "/app.zip":
			_, _ = w.Write(zipBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return root, target, server, raw
}

func TestSDKCheckAndApply(t *testing.T) {
	root, target, server, _ := sdkFixture(t)
	var events []Event
	cfg := &Config{
		AppID:   "com.example.sdk",
		Channel: "stable",
		Source: SourceConfig{
			Type:        SourceStatic,
			ManifestURL: server.URL + "/manifest.json",
		},
		AssetRules: []AssetRule{{OS: platform.Current().OS, Arch: platform.Current().Arch, Match: "app.zip", Format: "zip"}},
		Install: InstallConfig{
			Type: InstallDirectory, Path: target, KeepBackups: 1,
		},
		StateDir: filepath.Join(root, "state"),
	}
	u, err := New(Options{
		Config:         cfg,
		BaseDir:        root,
		CurrentVersion: "1.0.0",
		Events:         func(e Event) { events = append(events, e) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()

	ctx := context.Background()
	update, err := u.Check(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !update.Available || update.Version != "2.0.0" || update.CurrentVersion != "1.0.0" {
		t.Fatalf("update = %+v", update)
	}
	if update.Asset.SHA256 == "" || update.Asset.Name != "app.zip" {
		t.Fatalf("asset = %+v", update.Asset)
	}
	res, err := u.Apply(ctx, update, ApplyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "updated" || res.Version != "2.0.0" || res.PreviousVersion != "1.0.0" {
		t.Fatalf("result = %+v", res)
	}
	if got, _ := os.ReadFile(filepath.Join(target, "app")); string(got) != "v2" {
		t.Fatalf("installed = %q", got)
	}
	if len(events) == 0 {
		t.Fatal("no progress/log events were delivered")
	}

	again, err := u.Check(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if again.Available {
		t.Fatalf("update still available after apply: %+v", again)
	}
	if _, err := u.Apply(ctx, again, ApplyOptions{}); err == nil || Code(err) != "no_update" {
		t.Fatalf("expected no_update, got %v (%s)", err, Code(err))
	}
}

func TestSDKConfigPath(t *testing.T) {
	root, target, server, _ := sdkFixture(t)
	cfgPath := filepath.Join(root, "updater.json")
	body := map[string]any{
		"schema_version":  1,
		"app_id":          "com.example.sdk",
		"channel":         "stable",
		"current_version": "1.0.0",
		"source":          map[string]any{"type": "static", "manifest_url": server.URL + "/manifest.json"},
		"install":         map[string]any{"type": "directory", "path": target},
		"state_dir":       filepath.Join(root, "state"),
	}
	data, _ := json.Marshal(body)
	if err := os.WriteFile(cfgPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	u, err := New(Options{ConfigPath: cfgPath})
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	update, err := u.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !update.Available || update.Version != "2.0.0" {
		t.Fatalf("update = %+v", update)
	}
}

func TestSDKRequiresOneConfig(t *testing.T) {
	if _, err := New(Options{}); err == nil || Code(err) != "config" {
		t.Fatalf("empty options error = %v", err)
	}
	if _, err := New(Options{ConfigPath: "x", Config: &Config{}}); err == nil || Code(err) != "config" {
		t.Fatalf("both configs error = %v", err)
	}
}

func BenchmarkSDK(b *testing.B) {
	root, target, server, _ := sdkFixture(b)
	opts := Options{BaseDir: root, CurrentVersion: "2.0.0", Config: &Config{
		AppID: "com.example.sdk", Channel: "stable",
		Source:   SourceConfig{Type: SourceStatic, ManifestURL: server.URL + "/manifest.json"},
		Install:  InstallConfig{Type: InstallDirectory, Path: target, KeepBackups: 1},
		StateDir: filepath.Join(root, "state"),
	}}
	b.Run("NewClose", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			u, err := New(opts)
			if err != nil {
				b.Fatal(err)
			}
			u.Close()
		}
	})
	b.Run("CheckUpToDate", func(b *testing.B) {
		u, err := New(opts)
		if err != nil {
			b.Fatal(err)
		}
		defer u.Close()
		ctx := b.Context()
		b.ReportAllocs()
		for b.Loop() {
			update, err := u.Check(ctx)
			if err != nil {
				b.Fatal(err)
			}
			if update.Available || update.Version != "2.0.0" {
				b.Fatalf("unexpected check: %+v", update)
			}
		}
	})
}

func TestSDKReleaseChannels(t *testing.T) {
	_, _, _, raw := sdkFixture(t)
	template, err := manifest.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, channel, current, feed, latest, mode, wantCode string
		available, pre                                       bool
	}{
		{"default rejects preview", "", "1.0.0", "stable", "2.0.0-preview.1", "", "source", false, false},
		{"stable rejects nightly", " STABLE ", "1.0.0", "stable", "2.0.0-nightly.20261216.1.1", "", "source", false, false},
		{"stable rejects rc", "stable", "1.0.0", "stable", "2.0.0-rc.1", SourceNewest, "source_incomplete", false, false},
		{"wrong channel", "preview", "1.0.0", "beta", "2.0.0-beta.1", "", "source", false, false},
		{"chain skips beta", "stable", "1.0.0", "stable", "3.0.0-beta.1", SourceChain, "", true, false},
		{"newest skips beta", "stable", "1.0.0", "stable", "3.0.0-beta.1", SourceNewest, "", true, false},
		{"preview sequence", "preview", "v2.0.0-preview.9", "Preview", "2.0.0-preview.10", "", "", true, true},
		{"preview to stable", "stable", "2.0.0-preview.10", "stable", "2.0.0", "", "", true, false},
		{"rc to final", "preview", "2.0.0-rc.3", "preview", "2.0.0", "", "", true, false},
		{"no downgrade", "preview", "2.0.0", "preview", "2.0.0-rc.4", "", "", false, true},
		{"next major", "beta", "1.99.99", "beta", "2.0.0-alpha.1", "", "", true, true},
		{"build only", "stable", "V2.0.0+abc", "stable", "2.0.0+def", "", "", false, false},
		{"nightly retry", "nightly", "2.0.0-nightly.20261216.1.9", "nightly", "2.0.0-nightly.20261216.1.10", "", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := *template
			m.Channel, m.Version = tc.feed, tc.latest
			body, err := manifest.Marshal(&m)
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/fallback" {
					_, _ = w.Write(raw)
					return
				}
				_, _ = w.Write(body)
			}))
			defer server.Close()
			src := SourceConfig{Type: SourceStatic, ManifestURL: server.URL + "/primary"}
			want := tc.latest
			if tc.mode != "" {
				sources := []SourceConfig{src}
				if tc.available {
					sources = append(sources, SourceConfig{Type: SourceStatic, ManifestURL: server.URL + "/fallback"})
					want = template.Version
				}
				src = SourceConfig{Type: tc.mode, Sources: sources}
			}
			root := t.TempDir()
			cfg := &Config{AppID: template.AppID, Channel: tc.channel, Source: src, StateDir: filepath.Join(root, "state"), Install: InstallConfig{Type: InstallDirectory, Path: filepath.Join(root, "app")}}
			u, err := New(Options{Config: cfg, BaseDir: root, CurrentVersion: tc.current})
			if err != nil {
				t.Fatal(err)
			}
			defer u.Close()
			got, err := u.Check(t.Context())
			if tc.wantCode != "" {
				if Code(err) != tc.wantCode {
					t.Fatalf("want %s, got %+v, %v", tc.wantCode, got, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Version != want || got.Available != tc.available || got.Prerelease != tc.pre {
				t.Fatalf("unexpected update: %+v", got)
			}
		})
	}
}

func TestSDKGitHubPrereleaseFilter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var releases []map[string]any
		for _, tag := range []string{"v8.0.0-nightly.12", "v7.0.0", "v6.0.0-beta2", "v5.0.0-Beta.1", "v4.0.0-rc.2", "v4.0.0-beta.11", "v3.0.0", "v2.0.0-preview.1"} {
			releases = append(releases, map[string]any{"tag_name": tag, "prerelease": tag == "v7.0.0", "assets": []map[string]any{{
				"name": "app.zip", "digest": "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "browser_download_url": "https://example.org/app.zip", "size": 42,
			}}})
		}
		_ = json.NewEncoder(w).Encode(releases)
	}))
	defer server.Close()
	for _, tc := range []struct {
		name, channel, group string
		ids                  []string
		only, optIn          bool
		want                 string
	}{
		{"legacy", "beta", "", nil, false, false, "8.0.0-nightly.12"},
		{"beta and rc", "beta", SourceChain, []string{"beta", "rc"}, false, false, "4.0.0-rc.2"},
		{"exact beta", "beta", SourceNewest, []string{"beta"}, false, false, "4.0.0-beta.11"},
		{"preview promotion", "preview", "", []string{"preview"}, false, false, "3.0.0"},
		{"preview only", "preview", "", []string{"preview"}, true, false, "2.0.0-preview.1"},
		{"nightly", "nightly", "", []string{"nightly"}, true, false, "8.0.0-nightly.12"},
		{"stable gate", "stable", "", []string{"beta"}, false, false, "3.0.0"},
		{"explicit opt in", "stable", "", []string{"beta"}, false, true, "4.0.0-beta.11"},
		{"no match", "insider", "", []string{"insider"}, true, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			src := SourceConfig{Type: "github", Owner: "acme", Repo: "app", APIBase: server.URL, IncludePrerelease: tc.optIn}
			if tc.ids != nil {
				src.PrereleaseFilter = &PrereleaseFilter{Identifiers: tc.ids, Only: tc.only}
			}
			if tc.group != "" {
				src = SourceConfig{Type: tc.group, Sources: []SourceConfig{src}}
			}
			cfg := &Config{AppID: "com.example.app", Channel: tc.channel, Source: src, AssetRules: []AssetRule{{Match: "app.zip", Format: "zip"}}, Install: InstallConfig{Type: InstallDirectory, Path: filepath.Join(root, "app")}, StateDir: filepath.Join(root, "state")}
			u, err := New(Options{Config: cfg, BaseDir: root, CurrentVersion: "1.0.0"})
			if err != nil {
				t.Fatal(err)
			}
			defer u.Close()
			if tc.ids != nil {
				tc.ids[0] = "other"
			}
			got, err := u.Check(t.Context())
			if tc.want == "" {
				if Code(err) != "no_release" {
					t.Fatalf("expected no_release, got %+v, %v", got, err)
				}
				return
			}
			if err != nil || got.Version != tc.want {
				t.Fatalf("want %s, got %+v, %v", tc.want, got, err)
			}
		})
	}
}

func TestUpdateOwnership(t *testing.T) {
	for _, tc := range []struct{ policy, name, code string }{
		{"managed", "apt", "package_managed"}, {"auto", "custom", "package_managed"},
		{"auto", "error", "manager_detection"}, {"auto", "", ""}, {"self", "ignored", ""},
		{"disabled", "", "updates_disabled"}, {"typo", "", "config"},
	} {
		t.Run(tc.policy+tc.name, func(t *testing.T) {
			root, target, srv, _ := sdkFixture(t)
			cfg := &Config{AppID: "com.example.sdk", Channel: "stable", StateDir: filepath.Join(root, "state"),
				Source:     SourceConfig{Type: SourceStatic, ManifestURL: srv.URL + "/manifest.json"},
				AssetRules: []AssetRule{{OS: platform.Current().OS, Arch: platform.Current().Arch, Match: "app.zip", Format: "zip"}},
				Install:    InstallConfig{Type: InstallDirectory, Path: target, UpdatePolicy: tc.policy, Manager: "apt"}}
			u, err := New(Options{Config: cfg, CurrentVersion: "1.0.0", DetectManager: func(ctx context.Context, path string) (string, error) {
				if tc.policy != "auto" || path != target {
					t.Fatalf("unexpected detection: %s", path)
				}
				if tc.name == "error" {
					return "", errors.New("unknown ownership")
				}
				return tc.name, nil
			}})
			if tc.code == "config" {
				if Code(err) != "config" {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer u.Close()
			ctx := context.Background()
			if tc.policy == "disabled" {
				srv.Close()
			}
			update, err := u.Check(ctx)
			if tc.policy != "disabled" {
				if err != nil {
					t.Fatal(err)
				}
				if tc.code != "" {
					srv.Close()
				}
				_, err = u.Apply(ctx, update, ApplyOptions{})
			}
			if Code(err) != tc.code {
				t.Fatalf("want %s; got %v", tc.code, err)
			}
			if tc.code == "package_managed" {
				var managed *ManagedError
				if !errors.As(err, &managed) || managed.Manager != tc.name {
					t.Fatalf("owner: %v", err)
				}
			}
		})
	}
}

func TestSDKCloseReleasesIdleConnections(t *testing.T) {
	root, target, _, raw := sdkFixture(t)
	var open atomic.Int64
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(raw) }))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		switch s {
		case http.StateNew:
			open.Add(1)
		case http.StateClosed:
			open.Add(-1)
		}
	}
	srv.Start()
	defer srv.Close()
	cfg := &Config{AppID: "com.example.sdk", Channel: "stable", Source: SourceConfig{Type: SourceStatic, ManifestURL: srv.URL + "/manifest.json"}, Install: InstallConfig{Type: InstallDirectory, Path: target}, StateDir: filepath.Join(root, "state")}
	for range 32 {
		u, err := New(Options{Config: cfg, CurrentVersion: "2.0.0"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = u.Check(t.Context())
		u.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for open.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := open.Load(); n != 0 {
		t.Fatalf("%d connections still open after Close", n)
	}
}
