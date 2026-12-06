package wmlupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/manifest"
)

func newestManifest(t *testing.T, ver, channel, assetURL, os, arch, body string) []byte {
	t.Helper()
	sum := sha256.Sum256([]byte(body))
	raw, err := manifest.Marshal(&manifest.Manifest{
		SchemaVersion: manifest.SchemaVersion,
		AppID:         "com.example.newest",
		Channel:       channel,
		Version:       ver,
		Assets: []manifest.Asset{{
			Name: "app-linux-amd64", URL: assetURL, OS: os, Arch: arch,
			Format: "raw", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body)),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func newestUpdater(t *testing.T, current, strategy string, sources ...SourceConfig) *Updater {
	t.Helper()
	u, err := New(Options{
		CurrentVersion: current,
		Platform:       &Platform{OS: "linux", Arch: "amd64"},
		Config: &Config{
			AppID: "com.example.newest", Channel: "stable", StateDir: t.TempDir(),
			Source:  SourceConfig{Type: strategy, Sources: sources},
			Install: InstallConfig{Type: InstallExternal},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(u.Close)
	return u
}

func staticNewest(s *httptest.Server, path string) SourceConfig {
	return SourceConfig{Type: SourceStatic, ManifestURL: s.URL + path}
}

func TestNewestFindsFreshMirrorAfterGitHubRateLimitAndStaleMirror(t *testing.T) {
	stale := newestManifest(t, "1.12.0", "stable", "old", "linux", "amd64", "old")
	fresh := newestManifest(t, "1.14.1", "stable", "new", "linux", "amd64", "new")
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/example/app/releases":
			http.Error(w, "API rate limit exceeded", http.StatusForbidden)
		case "/gitee":
			_, _ = w.Write(stale)
		case "/cnb":
			_, _ = w.Write(fresh)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	github := SourceConfig{Type: SourceGitHub, APIBase: s.URL, Owner: "example", Repo: "app"}

	t.Run("newest finds available update", func(t *testing.T) {
		u := newestUpdater(t, "1.12.0", SourceNewest, github, staticNewest(s, "/gitee"), staticNewest(s, "/cnb"))
		got, err := u.Check(context.Background())
		if err != nil || !got.Available || got.Version != "1.14.1" {
			t.Fatalf("Check = %+v, %v; want 1.14.1 available", got, err)
		}
	})

	t.Run("partial cannot claim latest", func(t *testing.T) {
		u := newestUpdater(t, "1.12.0", SourceNewest, github, staticNewest(s, "/gitee"))
		got, err := u.Check(context.Background())
		if got != nil || Code(err) != "source_incomplete" {
			t.Fatalf("Check = %+v, %v; want source_incomplete", got, err)
		}
	})

	t.Run("healthy current sources can report latest", func(t *testing.T) {
		u := newestUpdater(t, "1.14.1", SourceNewest, staticNewest(s, "/gitee"), staticNewest(s, "/cnb"))
		got, err := u.Check(context.Background())
		if err != nil || got.Available || got.Version != "1.14.1" {
			t.Fatalf("Check = %+v, %v; want 1.14.1 not available", got, err)
		}
	})

	t.Run("ordered chain still stops early", func(t *testing.T) {
		u := newestUpdater(t, "1.12.0", SourceChain, github, staticNewest(s, "/gitee"), staticNewest(s, "/cnb"))
		got, err := u.Check(context.Background())
		if err != nil || got.Available || got.Version != "1.12.0" {
			t.Fatalf("Check = %+v, %v; want legacy chain result 1.12.0", got, err)
		}
	})
}

func TestNewestRejectsWrongChannelPlatformAndArtifact(t *testing.T) {
	good := newestManifest(t, "2.0.0", "stable", "good", "linux", "amd64", "good")
	manifests := map[string][]byte{
		"/good": good,
		"/os":   newestManifest(t, "5.0.0", "stable", "wrong", "darwin", "amd64", "new"),
		"/arch": newestManifest(t, "5.0.0", "stable", "wrong", "linux", "arm64", "new"),
		"/beta": newestManifest(t, "5.0.0-rc.1", "stable", "wrong", "linux", "amd64", "new"),
		"/chan": newestManifest(t, "5.0.0", "preview", "wrong", "linux", "amd64", "new"),
		"/http": newestManifest(t, "5.0.0", "stable", "http://example.invalid/file", "linux", "amd64", "new"),
		"/sha":  []byte(`{"schema_version":1,"app_id":"com.example.newest","channel":"stable","version":"5.0.0","assets":[{"name":"app-linux-amd64","os":"linux","arch":"amd64","url":"wrong","sha256":"bad"}]}`),
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := manifests[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(s.Close)
	u := newestUpdater(t, "1.0.0", SourceNewest,
		staticNewest(s, "/os"), staticNewest(s, "/arch"), staticNewest(s, "/beta"),
		staticNewest(s, "/chan"), staticNewest(s, "/http"), staticNewest(s, "/sha"),
		staticNewest(s, "/good"))
	got, err := u.Check(context.Background())
	if err != nil || !got.Available || got.Version != "2.0.0" {
		t.Fatalf("Check = %+v, %v; want 2.0.0", got, err)
	}
}

func TestNewestCheckIsConcurrentAndCancellationReachesSources(t *testing.T) {
	started := make(chan string, 2)
	done := make(chan struct{}, 2)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- r.URL.Path
		<-r.Context().Done()
		done <- struct{}{}
	}))
	t.Cleanup(s.Close)
	u := newestUpdater(t, "1.0.0", SourceNewest, staticNewest(s, "/one"), staticNewest(s, "/two"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := u.Check(ctx)
		result <- err
	}()
	for range 2 {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("both sources did not start while their requests were pending")
		}
	}
	cancel()
	select {
	case err := <-result:
		if Code(err) != "cancelled" || !errors.Is(err, context.Canceled) {
			t.Fatalf("Check got %v (%s); want cancelled", err, Code(err))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Check did not return after cancellation")
	}
	for range 2 {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("cancellation did not reach the source")
		}
	}
}

func TestNewestApplyUsesCheckedVersionAndDigestOnMirrorFailover(t *testing.T) {
	const payload = "checked bytes"
	good := newestManifest(t, "2.0.0", "stable", "fallback", "linux", "amd64", payload)
	primary := newestManifest(t, "2.0.0", "stable", "primary-asset", "linux", "amd64", payload)
	published := newestManifest(t, "3.0.0", "stable", "wrong-asset", "linux", "amd64", "newer bytes")
	wrong := newestManifest(t, "2.0.0", "stable", "wrong-asset", "linux", "amd64", "different bytes")
	var moved atomic.Bool
	var wrongDownloads atomic.Int32
	var repeatedChecks atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/primary":
			if moved.Load() {
				repeatedChecks.Add(1)
			}
			if moved.Load() {
				_, _ = w.Write(published)
			} else {
				_, _ = w.Write(primary)
			}
		case "/primary-asset":
			http.NotFound(w, r)
		case "/wrong":
			if moved.Load() {
				repeatedChecks.Add(1)
			}
			_, _ = w.Write(wrong)
		case "/mirror":
			if moved.Load() {
				repeatedChecks.Add(1)
			}
			_, _ = w.Write(good)
		case "/wrong-asset":
			wrongDownloads.Add(1)
			_, _ = fmt.Fprint(w, "different bytes")
		case "/fallback":
			_, _ = fmt.Fprint(w, payload)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	u := newestUpdater(t, "1.0.0", SourceNewest,
		staticNewest(s, "/primary"), staticNewest(s, "/wrong"), staticNewest(s, "/mirror"))
	upd, err := u.Check(context.Background())
	if err != nil || !upd.Available || upd.Version != "2.0.0" {
		t.Fatalf("Check = %+v, %v; want 2.0.0", upd, err)
	}
	moved.Store(true)
	res, err := u.Apply(context.Background(), upd, ApplyOptions{})
	if err != nil || res.Status != StatusDownloaded || res.Version != "2.0.0" {
		t.Fatalf("Apply = %+v, %v; want exact checked version", res, err)
	}
	if repeatedChecks.Load() != 0 {
		t.Fatal("Apply should reuse already checked mirrors")
	}
	data, err := os.ReadFile(res.ArtifactPath)
	if err != nil || string(data) != payload || wrongDownloads.Load() != 0 {
		t.Fatalf("downloaded = %q, %v; wrong digest endpoint requests = %d", data, err, wrongDownloads.Load())
	}
}

func TestNewestAcceptsUniversalMacOSManifestOnBothArchitectures(t *testing.T) {
	raw := newestManifest(t, "2.0.0", "stable", "asset.zip", "darwin", "universal", "asset")
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(raw)
	}))
	t.Cleanup(s.Close)
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			u, err := New(Options{
				CurrentVersion: "1.0.0",
				Platform:       &Platform{OS: "darwin", Arch: arch},
				Config: &Config{
					AppID: "com.example.newest", Channel: "stable", StateDir: t.TempDir(),
					Source:  SourceConfig{Type: SourceNewest, Sources: []SourceConfig{staticNewest(s, "/release")}},
					Install: InstallConfig{Type: InstallExternal},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer u.Close()
			got, err := u.Check(context.Background())
			if err != nil || !got.Available || got.Asset.Arch != arch {
				t.Fatalf("Check = %+v, %v; want universal asset usable on %s", got, err, arch)
			}
		})
	}
}
