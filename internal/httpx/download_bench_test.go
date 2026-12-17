package httpx

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// Model short network reads without storing a second artifact in the process.
type fragmentSource struct{}

func (fragmentSource) Read(p []byte) (int, error) {
	p = p[:min(len(p), 4096)]
	clear(p)
	return len(p), nil
}

const benchSize = 100 << 20

func (fragmentSource) RoundTrip(req *http.Request) (*http.Response, error) {
	resp := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), ContentLength: benchSize, Request: req}
	if value := req.Header.Get("Range"); value != "" {
		var start, end int64
		if _, err := fmt.Sscanf(value, "bytes=%d-%d", &start, &end); err != nil {
			return nil, err
		}
		resp.StatusCode = http.StatusPartialContent
		resp.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, benchSize))
		resp.ContentLength = end - start + 1
	}
	resp.Body = io.NopCloser(io.LimitReader(fragmentSource{}, resp.ContentLength))
	return resp, nil
}

func BenchmarkDownloadFragments(b *testing.B) {
	for _, workers := range []int{1, 8} {
		b.Run(fmt.Sprintf("workers%d", workers), func(b *testing.B) {
			client := &http.Client{Transport: fragmentSource{}}
			opts := DownloadOptions{
				URL:            "https://example.invalid/file",
				Dest:           filepath.Join(b.TempDir(), "artifact"),
				ExpectedSize:   benchSize,
				Concurrency:    workers,
				ExpectedSHA256: "20492a4d0d84f8beb1767f6616229f85d44c2827b64bdbfb260ee12fa1109e0e",
			}
			b.SetBytes(benchSize)
			b.ReportAllocs()
			for b.Loop() {
				n, err := Download(b.Context(), client, opts)
				if err != nil || n != benchSize {
					b.Fatalf("downloaded %d: %v", n, err)
				}
				if err := os.Remove(opts.Dest); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
