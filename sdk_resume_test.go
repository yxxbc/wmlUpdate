package wmlupdate

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSDKResumesAfterUpdaterRecreated(t *testing.T) {
	payload := strings.Repeat("exact artifact bytes\n", 1024)
	raw := newestManifest(t, "2.0.0", "stable", "package", "linux", "amd64", payload)
	var connected atomic.Bool
	var resumed atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest":
			_, _ = w.Write(raw)
		case "/package":
			if connected.Load() {
				resumed.Store(r.Header.Get("Range"))
				http.ServeContent(w, r, "package", time.Time{}, strings.NewReader(payload))
			} else if r.Header.Get("Range") == "" {
				w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
				_, _ = fmt.Fprint(w, payload[:4096])
			} else {
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	newUpdater := func() *Updater {
		t.Helper()
		u, err := New(Options{CurrentVersion: "1.0.0", Platform: &Platform{OS: "linux", Arch: "amd64"}, Config: &Config{
			AppID: "com.example.newest", Channel: "stable", StateDir: dir, Source: staticNewest(srv, "/manifest"),
			Install: InstallConfig{Type: InstallExternal}, Download: DownloadConfig{Retries: 1},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	first := newUpdater()
	checked, err := first.Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	res, firstErr := first.Apply(t.Context(), checked, ApplyOptions{})
	first.Close()
	if firstErr == nil || res != nil {
		t.Fatalf("interrupted download unexpectedly succeeded: %+v %v", res, firstErr)
	}
	files, err := os.ReadDir(filepath.Join(dir, "downloads"))
	if err != nil || len(files) != 1 || !strings.HasSuffix(files[0].Name(), ".part") {
		t.Fatalf("incomplete artifact was not preserved separately: %v %v", files, err)
	}
	connected.Store(true)
	second := newUpdater()
	defer second.Close()
	checked, err = second.Check(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	res, err = second.Apply(t.Context(), checked, ApplyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := resumed.Load(); got != "bytes=4096-" {
		t.Fatalf("recreated SDK requested %v", got)
	}
	body, err := os.ReadFile(res.ArtifactPath)
	if err != nil || string(body) != payload {
		t.Fatalf("unexpected artifact: %v", err)
	}
}
