package source

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/httpx"
	"github.com/yxxbc/wmlUpdate/internal/manifest"
	"github.com/yxxbc/wmlUpdate/internal/sign"
)

func TestMetadataCacheConcurrentAccess(t *testing.T) {
	dir := t.TempDir()
	cache := newMetadataCache(dir)
	const rawURL = "https://example.com/metadata.json"
	body := []byte(`{"version":"1.0.0"}`)
	if err := cache.put("key", cachedResponse{URL: rawURL, ETag: `"v1"`, Body: body}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, ok := cache.get("key", rawURL, 1<<10); !ok || !bytes.Equal(got.Body, body) {
				t.Errorf("concurrent get = %q, %v", got.Body, ok)
			}
			_ = cache.put("key", cachedResponse{URL: rawURL, ETag: `"v1"`, Body: body})
		}()
	}
	wg.Wait()
}

func TestMetadata304KeepsNetworkFreshnessAndPartitionsHeaders(t *testing.T) {
	var requests atomic.Int32
	var fail atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if fail.Load() {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		token := r.Header.Get("Authorization")
		const etag = `"shared-version"`
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		_, _ = w.Write([]byte(token))
	}))
	defer server.Close()
	dir := t.TempDir()
	b := base{client: server.Client(), cache: newMetadataCache(dir)}
	for _, want := range []string{"a", "b", "a", "b"} {
		buf, err := b.fetchMetadata(context.Background(), server.URL, map[string]string{"Authorization": want}, 100)
		if err != nil || string(buf) != want {
			t.Fatalf("request as %s = %q, %v", want, buf, err)
		}
	}
	// Authorization partitioning must be preserved across Updater instances.
	b.cache = newMetadataCache(dir)
	buf, err := b.fetchMetadata(context.Background(), server.URL, map[string]string{"Authorization": "b"}, 100)
	if err != nil || string(buf) != "b" {
		t.Fatalf("disk representation = %q, %v", buf, err)
	}
	fail.Store(true)
	_, err = b.fetchMetadata(context.Background(), server.URL, map[string]string{"Authorization": "a"}, 100)
	if err == nil || errors.Is(err, context.Canceled) || requests.Load() != 6 {
		t.Fatalf("cache masked server failure: requests = %d, err = %v", requests.Load(), err)
	}
}

func TestCached304DoesNotBypassManifestSignature(t *testing.T) {
	priv, pub, err := sign.Generate()
	if err != nil {
		t.Fatal(err)
	}
	pem, err := sign.EncodePublicPEM(pub)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	key := filepath.Join(dir, "public.pem")
	if err := os.WriteFile(key, pem, 0o600); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"schema_version":1,"app_id":"com.example.source","channel":"stable","version":"1.2.0","assets":[{"name":"app.zip","url":"app.zip","sha256":"` + strings.Repeat("a", 64) + `","size":128,"format":"zip"}]}`)
	signature := manifest.Sign(body, priv)
	var bad atomic.Bool
	var hits304 atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			if r.Header.Get("If-None-Match") == `"still-fresh"` {
				hits304.Add(1)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", `"still-fresh"`)
			_, _ = w.Write(body)
		case "/manifest.json.sig":
			if bad.Load() {
				_, _ = w.Write([]byte("invalid"))
				return
			}
			_, _ = w.Write([]byte(signature))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	cfg := writeCfg(t, dir, `{"type":"static","manifest_url":"`+server.URL+`/manifest.json"}`, `,"security":{"public_key_file":"`+filepath.ToSlash(key)+`"}`)
	client := httpx.NewClient(5*time.Second, httpx.Policy{AllowInsecure: true})
	p, err := New(cfg, client, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	bad.Store(true)
	if _, err := p.Fetch(context.Background()); err == nil || hits304.Load() != 1 {
		t.Fatalf("HTTP 304 let a bad signature through: hits304 = %d, err = %v", hits304.Load(), err)
	}
}

func TestMetadataWarmCacheBound(t *testing.T) {
	c := newMetadataCache(t.TempDir())
	for _, key := range []string{"one", "two", "three", "four", "five"} {
		if err := c.put(key, cachedResponse{URL: key, ETag: "v1", Body: []byte("payload")}); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.warm) != memoryCacheSlots {
		t.Fatalf("warm entries = %d, want %d", len(c.warm), memoryCacheSlots)
	}
	key := "five"
	large := bytes.Repeat([]byte{'a'}, memoryCacheMaxEntry+1)
	if err := c.put(key, cachedResponse{URL: key, ETag: "v2", Body: large}); err != nil {
		t.Fatal(err)
	}
	for _, entry := range c.warm {
		if entry.key == key {
			t.Fatal("oversized replacement retained in memory")
		}
	}
	got, ok := c.get(key, key, int64(len(large)))
	if !ok || !bytes.Equal(got.Body, large) {
		t.Fatal("oversized replacement must still revalidate from disk")
	}
	if _, ok := c.get(key, key, int64(len(large))-1); ok {
		t.Fatal("persisted oversized metadata escaped the response limit")
	}
}

func BenchmarkMetadata304(b *testing.B) {
	const size = 4096
	body := bytes.Repeat([]byte{'a'}, size)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"unchanged"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"unchanged"`)
		_, _ = w.Write(body)
	}))
	defer server.Close()
	for _, scenario := range []struct {
		name     string
		diskOnly bool
	}{{"disk_only", true}, {"warm", false}} {
		b.Run(scenario.name, func(b *testing.B) {
			s := base{client: server.Client(), cache: newMetadataCache(b.TempDir())}
			ctx := context.Background()
			if _, err := s.fetchMetadata(ctx, server.URL, nil, 1<<20); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if scenario.diskOnly {
					// Simulate the old per-request disk read and JSON decode.
					s.cache.warm = s.cache.warm[:0]
				}
				got, err := s.fetchMetadata(ctx, server.URL, nil, 1<<20)
				if err != nil || len(got) != size {
					b.Fatalf("got %d bytes: %v", len(got), err)
				}
			}
		})
	}
}

func TestMetadataCachePrune(t *testing.T) {
	dir := t.TempDir()
	cache := newMetadataCache(dir)
	now := time.Now()
	write := func(name string, size int, mod time.Time) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
		return path
	}
	var files []string
	for i := 0; i < 4; i++ {
		files = append(files, write(fmt.Sprintf("http-%c.json", 'a'+i), 10, now.Add(-time.Duration(4-i)*time.Hour)))
	}
	staleTmp := write(".http-stale.tmp", 8, now.Add(-2*time.Hour))
	freshTmp := write(".http-fresh.tmp", 8, now)

	if err := cache.prune(2, 1<<20, now); err != nil {
		t.Fatal(err)
	}
	for i, path := range files {
		_, err := os.Stat(path)
		if i < 2 && err == nil {
			t.Errorf("oldest entry %d was kept, want removed", i)
		}
		if i >= 2 && err != nil {
			t.Errorf("newest entry %d was removed: %v", i, err)
		}
	}
	if _, err := os.Stat(staleTmp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale temp file was kept: %v", err)
	}
	if _, err := os.Stat(freshTmp); err != nil {
		t.Errorf("fresh temp file was removed: %v", err)
	}

	// The byte budget also evicts the oldest entries.
	write("http-b.json", 10, now.Add(-time.Minute))
	write("http-c.json", 10, now)
	if err := cache.prune(100, 15, now); err != nil {
		t.Fatal(err)
	}
	kept, _ := filepath.Glob(filepath.Join(dir, "http-*.json"))
	if len(kept) != 1 {
		t.Fatalf("kept %d files under a 15-byte budget, want 1: %v", len(kept), kept)
	}
}

// Some origins return 200 and a validator even when the content is unchanged.
func BenchmarkMetadataRepeated200(b *testing.B) {
	body := bytes.Repeat([]byte{'a'}, 1<<20)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"same"`)
		_, _ = w.Write(body)
	}))
	defer server.Close()
	s := base{client: server.Client(), cache: newMetadataCache(b.TempDir())}
	if _, err := s.fetchMetadata(b.Context(), server.URL, nil, 1<<20); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		got, err := s.fetchMetadata(b.Context(), server.URL, nil, 1<<20)
		if err != nil || !bytes.Equal(got, body) {
			b.Fatalf("metadata response: %v", err)
		}
	}
	b.ReportMetric(float64(s.cache.puts-1), "rewrites")
}

func TestMetadataRepeated200RequiresExactMatch(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n <= 3 {
			w.Header().Set("ETag", "v1")
		} else if n == 4 {
			w.Header().Set("ETag", "v2")
		}
		if n <= 2 {
			_, _ = w.Write([]byte("a"))
		} else {
			_, _ = w.Write([]byte("b"))
		}
	}))
	defer server.Close()
	s := base{client: server.Client(), cache: newMetadataCache(t.TempDir())}
	for i, want := range []int{1, 1, 2, 3, 3} {
		got, err := s.fetchMetadata(t.Context(), server.URL, nil, 100)
		if err != nil || s.cache.puts != want || string(got) != []string{"a", "a", "b", "b", "b"}[i] {
			t.Fatalf("step %d got %q writes %d err %v", i, got, s.cache.puts, err)
		}
	}
	if calls.Load() != 5 {
		t.Fatal("skipped network check")
	}
	if _, ok := s.cache.get(server.URL, server.URL, 100); ok {
		t.Fatal("validator removal did not invalidate cache")
	}
}

func TestMetadataSmallSliceDoesNotPinLargeBuffer(t *testing.T) {
	cache := newMetadataCache(t.TempDir())
	cache.remember("key", cachedResponse{Body: make([]byte, 10, 1<<20)})
	got, ok := cache.warmGet("key", 10)
	if !ok || cap(got.Body) > memoryCacheMaxEntry {
		t.Fatal("retained oversized backing array")
	}
}

func TestMetadataPruneAcrossBatches(t *testing.T) {
	c := newMetadataCache(t.TempDir())
	now := time.Now()
	for i := range 300 {
		path := filepath.Join(c.dir, fmt.Sprintf("http-%03d.json", i))
		if err := os.WriteFile(path, []byte("xx"), 0600); err != nil {
			t.Fatal(err)
		}
		mod := now.Add(time.Duration(i) * time.Second)
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.prune(7, 9, now); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(c.dir)
	if err != nil || len(files) != 4 {
		t.Fatalf("kept %d files: %v", len(files), err)
	}
	for i, f := range files {
		if f.Name() != fmt.Sprintf("http-%03d.json", i+296) {
			t.Fatal(f.Name())
		}
	}
}
