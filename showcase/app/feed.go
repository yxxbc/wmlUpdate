package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// StartFeedServer starts the loopback static update feed.
func StartFeedServer(ws *Workspace) (*http.Server, string, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, "", fmt.Errorf("listen feed server: %w", err)
	}
	srv := &http.Server{
		Handler:           ws.FeedHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() { _ = srv.Serve(ln) }()
	return srv, "http://" + ln.Addr().String() + "/feed", nil
}

// FeedHandler serves the signed static feed with optional throttling so
// download progress is observable in the demo.
func (w *Workspace) FeedHandler() http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(rw, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/feed/") {
			http.NotFound(rw, r)
			return
		}
		rel := strings.TrimPrefix(r.URL.Path, "/feed/")
		parts := strings.SplitN(rel, "/", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" || strings.Contains(parts[1], "/") {
			http.NotFound(rw, r)
			return
		}
		scenarioID, name := parts[0], parts[1]
		if _, ok := scenarioByID(scenarioID); !ok {
			http.NotFound(rw, r)
			return
		}
		if strings.Contains(name, "..") || strings.HasPrefix(name, ".") {
			http.NotFound(rw, r)
			return
		}
		base := filepath.Join(w.FeedDir, scenarioID)
		full := filepath.Join(base, filepath.FromSlash(name))
		relCheck, err := filepath.Rel(base, full)
		if err != nil || strings.HasPrefix(relCheck, "..") {
			http.NotFound(rw, r)
			return
		}
		if name == "manifest.json" {
			w.serveJSON(rw, r, full)
			return
		}
		f, err := os.Open(full)
		if err != nil {
			http.NotFound(rw, r)
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || info.IsDir() {
			http.NotFound(rw, r)
			return
		}
		if name == "manifest.json.sig" {
			rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		}
		var out http.ResponseWriter = rw
		if strings.HasSuffix(name, ".zip") && w.Throttle > 0 {
			out = &throttleWriter{
				ResponseWriter: rw,
				ctx:            r.Context(),
				rate:           w.Throttle,
			}
		}
		http.ServeContent(out, r, name, info.ModTime(), f)
	})
}

func (w *Workspace) serveJSON(rw http.ResponseWriter, r *http.Request, full string) {
	data, err := os.ReadFile(full)
	if err != nil {
		http.NotFound(rw, r)
		return
	}
	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	rw.Header().Set("ETag", etag)
	rw.Header().Set("Content-Type", "application/json")
	rw.Header().Set("Cache-Control", "no-cache")
	if r.Header.Get("If-None-Match") == etag {
		rw.WriteHeader(http.StatusNotModified)
		return
	}
	if r.Method == http.MethodHead {
		rw.Header().Set("Content-Length", fmt.Sprint(len(data)))
		rw.WriteHeader(http.StatusOK)
		return
	}
	_, _ = rw.Write(data)
}

type throttleWriter struct {
	http.ResponseWriter
	ctx  context.Context
	rate int64
}

func (t *throttleWriter) Write(p []byte) (int, error) {
	const chunkSize = 32 << 10
	written := 0
	for len(p) > 0 {
		n := len(p)
		if n > chunkSize {
			n = chunkSize
		}
		if t.rate > 0 {
			delay := time.Duration(int64(n) * int64(time.Second) / t.rate)
			if delay > 0 {
				timer := time.NewTimer(delay)
				select {
				case <-t.ctx.Done():
					timer.Stop()
					return written, t.ctx.Err()
				case <-timer.C:
				}
			}
		}
		nw, err := t.ResponseWriter.Write(p[:n])
		written += nw
		if err != nil {
			return written, err
		}
		if f, ok := t.ResponseWriter.(http.Flusher); ok {
			f.Flush()
		}
		p = p[nw:]
		if nw < n {
			break
		}
	}
	return written, nil
}

func (t *throttleWriter) Flush() {
	if f, ok := t.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
