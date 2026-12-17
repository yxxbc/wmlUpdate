package lab

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

type fault struct {
	kind      string // fail | truncate
	remaining int
	status    int
	bytes     int64
}

type hold struct {
	match   string
	bytes   int64
	reached chan struct{}
	release chan struct{}
}

// ChaosServer serves a static feed directory and injects deterministic faults.
type ChaosServer struct {
	server *httptest.Server
	dir    string

	mu          sync.Mutex
	faults      map[string]*fault
	holds       []*hold
	counts      map[string]int
	ranges      int
	notModified int
}

// NewChaosServer starts a loopback server for dir.
func NewChaosServer(dir string) *ChaosServer {
	c := &ChaosServer{
		dir:    dir,
		faults: map[string]*fault{},
		counts: map[string]int{},
	}
	c.server = httptest.NewServer(http.HandlerFunc(c.handle))
	return c
}

// URL returns the loopback base URL.
func (c *ChaosServer) URL() string { return c.server.URL }

// Close stops the server.
func (c *ChaosServer) Close() { c.server.Close() }

// Count returns requests matching the exact path suffix.
func (c *ChaosServer) Count(path string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	total := 0
	for k, v := range c.counts {
		if strings.HasSuffix(k, path) {
			total += v
		}
	}
	return total
}

// TotalCount returns all served requests.
func (c *ChaosServer) TotalCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	total := 0
	for _, v := range c.counts {
		total += v
	}
	return total
}

// RangeRequests returns how many requests carried a Range header.
func (c *ChaosServer) RangeRequests() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ranges
}

// NotModified returns how many manifest requests were answered with 304.
func (c *ChaosServer) NotModified() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.notModified
}

// ResetChaos clears pending faults and holds between scenarios.
func (c *ChaosServer) ResetChaos() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.faults = map[string]*fault{}
	c.holds = nil
}

// FailNext fails the next n matching requests with status.
func (c *ChaosServer) FailNext(path string, n int, status int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.faults[path] = &fault{kind: "fail", remaining: n, status: status}
}

// TruncateNext closes the next n matching responses after bytes bytes.
func (c *ChaosServer) TruncateNext(path string, n int, bytes int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.faults[path] = &fault{kind: "truncate", remaining: n, bytes: bytes}
}

// HoldNext blocks the next matching request. With bytes > 0 the server sends
// that prefix and holds the connection open; with bytes == 0 it holds before
// sending anything. The returned channel signals when the request arrived and
// release must be called to let the handler finish.
func (c *ChaosServer) HoldNext(path string, bytes int64) (<-chan struct{}, func()) {
	h := &hold{match: path, bytes: bytes, reached: make(chan struct{}), release: make(chan struct{})}
	c.mu.Lock()
	c.holds = append(c.holds, h)
	c.mu.Unlock()
	var once sync.Once
	release := func() {
		once.Do(func() { close(h.release) })
	}
	return h.reached, release
}

func (c *ChaosServer) handle(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	c.mu.Lock()
	c.counts[path]++
	if r.Header.Get("Range") != "" {
		c.ranges++
	}
	c.mu.Unlock()

	if h := c.takeHold(path); h != nil {
		c.serveHeld(w, r, path, h)
		return
	}
	if f := c.takeFault(path); f != nil {
		if f.kind == "fail" {
			if f.status == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "0")
			}
			http.Error(w, "injected fault", f.status)
			return
		}
		c.serveTruncated(w, r, path, f.bytes)
		return
	}
	c.serveFile(w, r, path)
}

func (c *ChaosServer) takeHold(path string) *hold {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, h := range c.holds {
		if strings.HasSuffix(path, h.match) {
			c.holds = append(c.holds[:i], c.holds[i+1:]...)
			return h
		}
	}
	return nil
}

func (c *ChaosServer) takeFault(path string) *fault {
	c.mu.Lock()
	defer c.mu.Unlock()
	for suffix, f := range c.faults {
		if strings.HasSuffix(path, suffix) && f.remaining > 0 {
			f.remaining--
			copy := *f
			return &copy
		}
	}
	return nil
}

func (c *ChaosServer) resolve(path string) (string, bool) {
	clean := filepath.Clean("/" + path)
	if strings.Contains(path, "..") || clean == "/" {
		return "", false
	}
	full := filepath.Join(c.dir, filepath.FromSlash(strings.TrimPrefix(clean, "/")))
	rel, err := filepath.Rel(c.dir, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return full, true
}

func (c *ChaosServer) serveFile(w http.ResponseWriter, r *http.Request, path string) {
	full, ok := c.resolve(path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if strings.HasSuffix(path, "/manifest.json") {
		data, err := os.ReadFile(full)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		sum := sha256.Sum256(data)
		etag := `"` + hex.EncodeToString(sum[:16]) + `"`
		if r.Header.Get("If-None-Match") == etag {
			w.Header().Set("ETag", etag)
			c.mu.Lock()
			c.notModified++
			c.mu.Unlock()
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		_, _ = w.Write(data)
		return
	}
	http.ServeFile(w, r, full)
}

func (c *ChaosServer) serveTruncated(w http.ResponseWriter, r *http.Request, path string, bytes int64) {
	full, ok := c.resolve(path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	data, err := os.ReadFile(full)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if bytes <= 0 || bytes >= int64(len(data)) {
		bytes = int64(len(data)) / 2
	}
	if bytes == 0 {
		bytes = 1
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Accept-Ranges", "bytes")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data[:bytes])
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	panic(http.ErrAbortHandler)
}

func (c *ChaosServer) serveHeld(w http.ResponseWriter, r *http.Request, path string, h *hold) {
	close(h.reached)
	if h.bytes <= 0 {
		select {
		case <-h.release:
		case <-r.Context().Done():
			return
		}
		c.serveFile(w, r, path)
		return
	}
	full, ok := c.resolve(path)
	if !ok {
		http.NotFound(w, r)
		return
	}
	data, err := os.ReadFile(full)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	n := h.bytes
	if n >= int64(len(data)) {
		n = int64(len(data)) / 2
	}
	if n <= 0 {
		n = 1
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Accept-Ranges", "bytes")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data[:n])
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	select {
	case <-h.release:
	case <-r.Context().Done():
	}
}
