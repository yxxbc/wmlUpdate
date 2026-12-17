package wmlupdate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/manifest"
	"github.com/yxxbc/wmlUpdate/internal/platform"
)

func TestSDKAdaptiveMirrors(t *testing.T) {
	raw, err := manifest.Marshal(&manifest.Manifest{
		SchemaVersion: 1,
		AppID:         "com.example.mirrors",
		Channel:       "stable",
		Version:       "2.0.0",
		PublishedAt:   "2026-01-01T00:00:00Z",
		Assets: []manifest.Asset{{
			Name: "app.bin", URL: "app.bin", Format: "raw",
			OS: platform.Current().OS, Arch: platform.Current().Arch,
			SHA256: strings.Repeat("a", 64), Size: 10,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var firstCalls, secondCalls atomic.Int32
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		firstCalls.Add(1)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer first.Close()
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondCalls.Add(1)
		if r.URL.Path != "/manifest.json" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(raw)
	}))
	defer second.Close()

	root := t.TempDir()
	cfg := &Config{
		AppID:          "com.example.mirrors",
		Channel:        "stable",
		CurrentVersion: "1.0.0",
		Source: SourceConfig{
			Type:   SourceMirrors,
			Health: MirrorHealthConfig{FailureThreshold: 1, Cooldown: time.Hour},
			Sources: []SourceConfig{
				{Type: SourceStatic, ManifestURL: first.URL + "/manifest.json"},
				{Type: SourceStatic, ManifestURL: second.URL + "/manifest.json"},
			},
		},
		Install:  InstallConfig{Type: InstallExternal},
		StateDir: filepath.Join(root, "state"),
		Download: DownloadConfig{Retries: 1},
	}
	u, err := New(Options{Config: cfg, BaseDir: root})
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	update, err := u.Check(context.Background())
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !update.Available || update.Version != "2.0.0" {
		t.Fatalf("update = %+v", update)
	}
	firstAttempts := firstCalls.Load()
	if firstAttempts == 0 || secondCalls.Load() == 0 {
		t.Fatalf("mirror calls = %d/%d", firstAttempts, secondCalls.Load())
	}
	if _, err := os.Stat(filepath.Join(root, "state", "cache", "mirror-health.json")); err != nil {
		t.Fatalf("health cache missing: %v", err)
	}
	if _, err := u.Check(context.Background()); err != nil {
		t.Fatalf("second Check: %v", err)
	}
	if firstCalls.Load() != firstAttempts {
		t.Fatalf("failing mirror retried after cooldown was set: %d -> %d", firstAttempts, firstCalls.Load())
	}
}
