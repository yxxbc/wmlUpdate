package source

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

type cachedResponse struct {
	URL          string `json:"url"`
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"last_modified,omitempty"`
	Body         []byte `json:"body"`
}

const (
	// Keep common small feeds warm without retaining large asset listings.
	memoryCacheSlots    = 4
	memoryCacheMaxEntry = 16 << 10

	// Bound the on-disk conditional-request cache. Metadata responses can be
	// large (a GitHub release listing is up to 32 MiB), so both entry count and
	// total size are capped. Pruning runs at most hourly or every 32 writes,
	// keeping the hot path free of directory scans.
	cacheMaxFiles   = 256
	cacheMaxBytes   = 64 << 20
	cachePruneEvery = 32
	cachePruneAge   = time.Hour
	cacheTempAge    = time.Hour
)

type memoryEntry struct {
	key      string
	response cachedResponse
}

type metadataCache struct {
	dir  string
	mu   sync.Mutex
	warm []memoryEntry
	next int

	puts      int
	lastPrune time.Time
}

func newMetadataCache(dir string) *metadataCache {
	return &metadataCache{dir: dir}
}

// metadataKey partitions conditional representations by configured headers.
// Header values (including credentials) are never written into cache data.
func metadataKey(rawURL string, headers map[string]string) string {
	if len(headers) == 0 {
		return rawURL
	}
	h := sha256.New()
	for _, key := range slices.Sorted(maps.Keys(headers)) {
		value := headers[key]
		_, _ = fmt.Fprintf(h, "%d:%s%d:%s", len(key), key, len(value), value)
	}
	return rawURL + "\x00" + hex.EncodeToString(h.Sum(nil))
}

func (c *metadataCache) path(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(c.dir, "http-"+hex.EncodeToString(sum[:8])+".json")
}

func (c *metadataCache) remember(key string, response cachedResponse) {
	// A short slice can otherwise pin a much larger HTTP backing array.
	if len(response.Body) <= memoryCacheMaxEntry && cap(response.Body) > memoryCacheMaxEntry {
		response.Body = slices.Clone(response.Body)
	}
	for i := range c.warm {
		if c.warm[i].key == key {
			if len(response.Body) <= memoryCacheMaxEntry {
				c.warm[i].response = response
			} else {
				c.warm[i] = memoryEntry{}
			}
			return
		}
	}
	if len(response.Body) > memoryCacheMaxEntry {
		return
	}
	v := memoryEntry{key: key, response: response}
	if len(c.warm) < memoryCacheSlots {
		c.warm = append(c.warm, v)
		return
	}
	c.warm[c.next] = v
	c.next = (c.next + 1) % memoryCacheSlots
}

func (c *metadataCache) get(key, rawURL string, maxBytes int64) (cachedResponse, bool) {
	if c == nil || c.dir == "" {
		return cachedResponse{}, false
	}
	if entry, ok := c.warmGet(key, maxBytes); ok {
		return entry, true
	}
	// Read and decode outside the mutex: concurrent "newest" discovery shares
	// one cache, and disk I/O must not serialize independent sources.
	f, err := os.Open(c.path(key))
	if err != nil {
		return cachedResponse{}, false
	}
	defer f.Close()
	// The JSON stores base64-encoded bytes and HTTP validator strings. Bound
	// reads even when a saved cache file is corrupt.
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxBytes*2+(64<<10) {
		return cachedResponse{}, false
	}
	data := make([]byte, int(info.Size()))
	if _, err := io.ReadFull(f, data); err != nil {
		return cachedResponse{}, false
	}
	var entry cachedResponse
	if err := json.Unmarshal(data, &entry); err != nil || entry.URL != rawURL || len(entry.Body) == 0 || int64(len(entry.Body)) > maxBytes {
		return cachedResponse{}, false
	}
	c.mu.Lock()
	c.remember(key, entry)
	c.mu.Unlock()
	return entry, true
}

func (c *metadataCache) warmGet(key string, maxBytes int64) (cachedResponse, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, v := range c.warm {
		if v.key == key && int64(len(v.response.Body)) <= maxBytes {
			return v.response, true
		}
	}
	return cachedResponse{}, false
}

func (c *metadataCache) forget(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.warm {
		if c.warm[i].key == key {
			c.warm[i] = memoryEntry{}
		}
	}
}

func (c *metadataCache) put(key string, entry cachedResponse) error {
	if c == nil || c.dir == "" {
		return nil
	}
	if entry.ETag == "" && entry.LastModified == "" {
		// The latest representation is not cacheable. Do not send historic
		// validators on a later request.
		c.forget(key)
		_ = os.Remove(c.path(key))
		return nil
	}
	c.mu.Lock()
	c.remember(key, entry)
	c.mu.Unlock()
	// Persist outside the mutex; rename keeps readers from seeing a torn file.
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return err
	}
	path := c.path(key)
	tmp, err := os.CreateTemp(c.dir, ".http-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := json.NewEncoder(tmp).Encode(entry); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	c.maybePrune()
	return nil
}

// maybePrune bounds the disk cache without paying for a directory scan on
// every metadata write.
func (c *metadataCache) maybePrune() {
	c.mu.Lock()
	c.puts++
	now := time.Now()
	due := c.puts%cachePruneEvery == 0 || now.Sub(c.lastPrune) >= cachePruneAge
	if due {
		c.lastPrune = now
	}
	c.mu.Unlock()
	if due {
		_ = c.prune(cacheMaxFiles, cacheMaxBytes, now)
	}
}

// prune keeps the newest entries within both the file and byte budget and
// removes stale temp files left by a crash. Oldest entries are removed first.
func (c *metadataCache) prune(maxFiles int, maxBytes int64, now time.Time) error {
	d, err := os.Open(c.dir)
	if err != nil {
		return err
	}
	defer d.Close()
	type cacheFile struct {
		path string
		size int64
		mod  time.Time
	}
	// Only the newest maxFiles candidates can survive the byte budget.
	// Limit transient memory even after a long period without pruning.
	const batch = 128
	files := make([]cacheFile, 0, maxFiles+batch)
	for {
		entries, readErr := d.ReadDir(batch)
		for _, entry := range entries {
			name := entry.Name()
			temp := strings.HasPrefix(name, ".http-") && strings.HasSuffix(name, ".tmp")
			if !temp && !(strings.HasPrefix(name, "http-") && strings.HasSuffix(name, ".json")) {
				continue
			}
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			path := filepath.Join(c.dir, name)
			if temp {
				if now.Sub(info.ModTime()) >= cacheTempAge {
					_ = os.Remove(path)
				}
				continue
			}
			files = append(files, cacheFile{path: path, size: info.Size(), mod: info.ModTime()})
		}
		if readErr != nil && readErr != io.EOF {
			return readErr
		}
		if len(files) > maxFiles || readErr == io.EOF {
			slices.SortFunc(files, func(a, b cacheFile) int {
				if n := b.mod.Compare(a.mod); n != 0 {
					return n
				}
				return strings.Compare(a.path, b.path)
			})
			for len(files) > maxFiles {
				last := len(files) - 1
				_ = os.Remove(files[last].path)
				files = files[:last]
			}
		}
		if readErr == io.EOF {
			break
		}
	}
	for i, file := range files {
		if file.size > maxBytes {
			for _, old := range files[i:] {
				_ = os.Remove(old.path)
			}
			break
		}
		maxBytes -= file.size
	}
	return nil
}
