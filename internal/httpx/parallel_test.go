package httpx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func testPayload(size int) []byte {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i*31 + i>>8)
	}
	return data
}

func digestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestDownloadParallelUsesRanges(t *testing.T) {
	data := testPayload(5 << 20)
	var requests, ranged atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Range") != "" {
			ranged.Add(1)
		}
		http.ServeContent(w, r, "artifact.bin", time.Time{}, bytes.NewReader(data))
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "artifact.bin")
	var progress atomic.Int64
	n, err := Download(context.Background(), NewClient(time.Minute, Policy{}), DownloadOptions{
		URL:            srv.URL,
		Dest:           dest,
		ExpectedSize:   int64(len(data)),
		ExpectedSHA256: digestOf(data),
		Concurrency:    4,
		Progress: func(current, _ int64) {
			progress.Store(current)
		},
	})
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if n != int64(len(data)) {
		t.Fatalf("downloaded %d bytes, want %d", n, len(data))
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("downloaded content differs")
	}
	if ranged.Load() < 4 {
		t.Fatalf("only %d range requests, want at least 4", ranged.Load())
	}
	if progress.Load() < int64(len(data)) {
		t.Fatalf("progress ended at %d, want %d", progress.Load(), len(data))
	}
}

func TestDownloadParallelFallsBackWithoutRanges(t *testing.T) {
	data := testPayload(5 << 20)
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "artifact.bin")
	n, err := Download(context.Background(), NewClient(time.Minute, Policy{}), DownloadOptions{
		URL:            srv.URL,
		Dest:           dest,
		ExpectedSize:   int64(len(data)),
		ExpectedSHA256: digestOf(data),
		Concurrency:    4,
	})
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if n != int64(len(data)) {
		t.Fatalf("downloaded %d bytes, want %d", n, len(data))
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("downloaded content differs")
	}
	if requests.Load() > 3 {
		t.Fatalf("fallback made %d requests, want at most 3", requests.Load())
	}
}

func TestDownloadStallTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = w.Write([]byte("partial"))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "artifact.bin")
	start := time.Now()
	_, err := Download(context.Background(), NewClient(time.Minute, Policy{}), DownloadOptions{
		URL:             srv.URL,
		Dest:            dest,
		ExpectedSize:    1000,
		AllowUnverified: true,
		Retries:         0,
		StallTimeout:    150 * time.Millisecond,
	})
	if !errors.Is(err, ErrStalled) {
		t.Fatalf("got %v, want ErrStalled", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("stall detection took %s", elapsed)
	}
}

func TestGetBytesRetriesBrokenBody(t *testing.T) {
	var requests atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("hijacking unsupported")
				return
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			fmt.Fprint(conn, "HTTP/1.1 200 OK\r\nContent-Length: 11\r\n\r\nhello")
			_ = conn.Close()
			return
		}
		_, _ = io.WriteString(w, "hello world")
	}))
	defer srv.Close()

	body, _, status, err := GetBytes(context.Background(), NewClient(time.Minute, Policy{}), srv.URL, nil, 1<<20, 2)
	if err != nil {
		t.Fatalf("GetBytes: %v", err)
	}
	if status != http.StatusOK || string(body) != "hello world" {
		t.Fatalf("status=%d body=%q", status, body)
	}
}

func TestParseContentRange(t *testing.T) {
	cases := []struct {
		in         string
		start, end int64
		total      int64
		wantErr    bool
	}{
		{"bytes 0-0/100", 0, 0, 100, false},
		{"bytes 10-19/100", 10, 19, 100, false},
		{"bytes 0-9/*", 0, 9, -1, false},
		{"bytes 0-9", 0, 0, 0, true},
		{"bytes x-9/100", 0, 0, 0, true},
		{"bytes 10-9/100", 0, 0, 0, true},
		{"bytes 10-19/10", 0, 0, 0, true},
		{"", 0, 0, 0, true},
	}
	for _, tc := range cases {
		start, end, total, err := parseContentRange(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("parseContentRange(%q) error=%v wantErr=%v", tc.in, err, tc.wantErr)
			continue
		}
		if tc.wantErr {
			continue
		}
		if start != tc.start || end != tc.end || total != tc.total {
			t.Errorf("parseContentRange(%q) = %d-%d/%d", tc.in, start, end, total)
		}
	}
}

func TestSplitRangesCoversFile(t *testing.T) {
	for _, size := range []int64{1, 8, 1000, 5 << 20, 5<<20 + 7, 1<<32 + 1, math.MaxInt64} {
		ranges := splitRanges(size, 4)
		if ranges[0].start != 0 || ranges[len(ranges)-1].end != size-1 {
			t.Fatalf("size %d: ranges %v do not cover the file", size, ranges)
		}
		for i := 1; i < len(ranges); i++ {
			if ranges[i].start != ranges[i-1].end+1 {
				t.Fatalf("size %d: gap between %v and %v", size, ranges[i-1], ranges[i])
			}
		}
	}
}

func TestPreflightPreservesResumeBeforeNetwork(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("capacity unavailable")
	}
	dest := filepath.Join(t.TempDir(), "artifact")
	if err := os.WriteFile(dest+".part", []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer srv.Close()
	n, err := Download(t.Context(), srv.Client(), DownloadOptions{URL: srv.URL, Dest: dest, ExpectedSHA256: digestOf([]byte("test")), ExpectedSize: math.MaxInt64, MaxBytes: math.MaxInt64, Concurrency: 8})
	if !errors.Is(err, syscall.ENOSPC) || requests.Load() != 0 || n != 4 {
		t.Fatalf("download %d requests %d: %v", n, requests.Load(), err)
	}
	if got, err := os.ReadFile(dest + ".part"); err != nil || string(got) != "keep" {
		t.Fatalf("resume bytes %q: %v", got, err)
	}
	if _, _, _, err := parseContentRange("bytes 0-9223372036854775807/1"); !errors.Is(err, errRangeResponse) {
		t.Fatal("accepted overflowing range")
	}
}
