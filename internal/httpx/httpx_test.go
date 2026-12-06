package httpx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCheckURL(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw       string
		allowHTTP bool
		hosts     []string
		ok        bool
	}{
		{"https://example.com/a", false, nil, true},
		{"http://example.com/a", false, nil, false},
		{"http://example.com/a", true, nil, true},
		{"http://127.0.0.1:8080/a", false, nil, true},
		{"https://api.example.com/a", false, []string{"api.example.com"}, true},
		{"https://cdn.example.com/a", false, []string{"api.example.com"}, false},
		{"https://a.example.com/a", false, []string{"*.example.com"}, true},
		{"https://example.com.evil/a", false, []string{"*.example.com"}, false},
	}
	for _, tc := range cases {
		u, _ := url.Parse(tc.raw)
		err := CheckURL(u, Policy{AllowInsecure: tc.allowHTTP, AllowedHosts: tc.hosts})
		if (err == nil) != tc.ok {
			t.Errorf("CheckURL(%s, allow=%v, hosts=%v) error=%v, want ok=%v", tc.raw, tc.allowHTTP, tc.hosts, err, tc.ok)
		}
	}
}

func TestDownloadAndResume(t *testing.T) {
	content := []byte(strings.Repeat("verified artifact data ", 1000))
	sum := sha256.Sum256(content)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "app.bin", time.Now(), strings.NewReader(string(content)))
	}))
	defer server.Close()
	client := NewClient(10*time.Second, Policy{})
	dest := filepath.Join(t.TempDir(), "app.bin")
	part := dest + ".part"
	if err := os.WriteFile(part, content[:100], 0o600); err != nil {
		t.Fatal(err)
	}
	progress := int64(0)
	n, err := Download(context.Background(), client, DownloadOptions{
		URL:            server.URL + "/app.bin",
		Dest:           dest,
		ExpectedSHA256: hex.EncodeToString(sum[:]),
		ExpectedSize:   int64(len(content)),
		Retries:        1,
		Progress:       func(current, total int64) { progress = current },
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != int64(len(content)) || progress != int64(len(content)) {
		t.Fatalf("n=%d progress=%d want %d", n, progress, len(content))
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != string(content) {
		t.Fatalf("downloaded content mismatch: %v", err)
	}
	if _, err := os.Stat(part); !os.IsNotExist(err) {
		t.Fatalf("part file should be gone: %v", err)
	}
}

func TestDownloadRejectsBadChecksum(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("corrupt"))
	}))
	defer server.Close()
	client := NewClient(10*time.Second, Policy{})
	dest := filepath.Join(t.TempDir(), "app.bin")
	_, err := Download(context.Background(), client, DownloadOptions{
		URL:            server.URL,
		Dest:           dest,
		ExpectedSHA256: strings.Repeat("0", 64),
		Retries:        0,
	})
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum error, got %v", err)
	}
	if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) {
		t.Fatalf("unverified file became visible: %v", statErr)
	}
}

func TestDownloadRequiresHash(t *testing.T) {
	client := NewClient(time.Second, Policy{})
	_, err := Download(context.Background(), client, DownloadOptions{
		URL:  "http://127.0.0.1:1/a",
		Dest: filepath.Join(t.TempDir(), "a"),
	})
	if err == nil || !strings.Contains(err.Error(), "expected SHA-256") {
		t.Fatalf("expected hash refusal, got %v", err)
	}
}

func TestGetBytesRetriesAnd304(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("try later"))
			return
		}
		if r.Header.Get("If-None-Match") == `"etag-1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"etag-1"`)
		_, _ = fmt.Fprint(w, `{"ok":true}`)
	}))
	defer server.Close()
	client := NewClient(10*time.Second, Policy{})
	body, headers, status, err := GetBytes(context.Background(), client, server.URL, nil, 1<<20, 2)
	if err != nil || status != http.StatusOK || string(body) != `{"ok":true}` {
		t.Fatalf("first GetBytes: %s %d %v", body, status, err)
	}
	if headers.Get("ETag") != `"etag-1"` {
		t.Fatalf("etag = %q", headers.Get("ETag"))
	}
	body, _, status, err = GetBytes(context.Background(), client, server.URL, map[string]string{"If-None-Match": `"etag-1"`}, 1<<20, 0)
	if err != nil || status != http.StatusNotModified || body != nil {
		t.Fatalf("304 GetBytes: %s %d %v", body, status, err)
	}
}

func TestParseRetryAfter(t *testing.T) {
	if got := parseRetryAfter("2"); got != 2*time.Second {
		t.Fatalf("numeric Retry-After = %v", got)
	}
	if got := parseRetryAfter("0"); got != 0 {
		t.Fatalf("zero Retry-After = %v", got)
	}
}

func TestExplicitProxy(t *testing.T) {
	var seenHost string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHost = r.Host
		_, _ = w.Write([]byte("via proxy"))
	}))
	defer proxy.Close()
	client := NewClient(5*time.Second, Policy{Proxy: proxy.URL, AllowInsecure: true})
	body, _, status, err := GetBytes(context.Background(), client, "http://upstream.invalid/check", nil, 1<<20, 0)
	if err != nil || status != http.StatusOK || string(body) != "via proxy" {
		t.Fatalf("proxy request: body=%q status=%d err=%v", body, status, err)
	}
	if seenHost != "upstream.invalid" {
		t.Fatalf("proxy saw host %q", seenHost)
	}
}

func TestVerifiedPartialCanResumeOnNextMirror(t *testing.T) {
	payload := strings.Repeat("resumable package\n", 1024)
	sum := sha256.Sum256([]byte(payload))
	var gotRange atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("/disconnect", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
		_, _ = fmt.Fprint(w, payload[:4096])
	})
	mux.HandleFunc("/mirror", func(w http.ResponseWriter, r *http.Request) {
		gotRange.Store(r.Header.Get("Range"))
		http.ServeContent(w, r, "package", time.Time{}, strings.NewReader(payload))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client := NewClient(time.Second, Policy{})
	opts := DownloadOptions{Dest: filepath.Join(t.TempDir(), "package"), ExpectedSize: int64(len(payload)), ExpectedSHA256: hex.EncodeToString(sum[:]), URL: srv.URL + "/disconnect"}
	if _, err := Download(t.Context(), client, opts); err == nil {
		t.Fatal("a disconnected response must not publish a partial download")
	}
	if _, err := os.Stat(opts.Dest); !os.IsNotExist(err) {
		t.Fatalf("expected no visible destination; got %v", err)
	}
	opts.URL = srv.URL + "/mirror"
	if _, err := Download(t.Context(), client, opts); err != nil {
		t.Fatal(err)
	}
	if gotRange.Load() != "bytes=4096-" {
		t.Fatalf("mirror got %q, want a range for the remaining bytes", gotRange.Load())
	}
	if out, err := os.ReadFile(opts.Dest); err != nil || string(out) != payload {
		t.Fatalf("result was not the verified full artifact: %v", err)
	}
}

func TestResumeRestartsOnceWhenPartialCannotBeUsed(t *testing.T) {
	const payload = "the verified complete package"
	sum := sha256.Sum256([]byte(payload))
	for _, tc := range []struct {
		name, part string
		status     int
		malformed  bool
	}{
		{"server rejects range", payload[:4], http.StatusRequestedRangeNotSatisfiable, false},
		{"unusable content-range", payload[:4], http.StatusPartialContent, true},
		{"local partial no longer matches", "junk", http.StatusPartialContent, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rangeCount, fullCount atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Range") == "" {
					fullCount.Add(1)
					_, _ = fmt.Fprint(w, payload)
					return
				}
				rangeCount.Add(1)
				if tc.status != http.StatusPartialContent {
					w.WriteHeader(tc.status)
					return
				}
				if tc.malformed {
					w.Header().Set("Content-Range", "bytes 4-8/9")
					w.WriteHeader(http.StatusPartialContent)
					_, _ = fmt.Fprint(w, payload[4:9])
					return
				}
				http.ServeContent(w, r, "package", time.Time{}, strings.NewReader(payload))
			}))
			defer server.Close()
			dest := filepath.Join(t.TempDir(), "package")
			if err := os.WriteFile(dest+".part", []byte(tc.part), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Download(t.Context(), NewClient(time.Second, Policy{}), DownloadOptions{
				URL: server.URL, Dest: dest, ExpectedSize: int64(len(payload)), ExpectedSHA256: hex.EncodeToString(sum[:]), Retries: 0,
			}); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(dest)
			if err != nil || string(got) != payload || rangeCount.Load() != 1 || fullCount.Load() != 1 {
				t.Fatalf("artifact=%q err=%v, attempts range=%d full=%d", got, err, rangeCount.Load(), fullCount.Load())
			}
		})
	}
}
