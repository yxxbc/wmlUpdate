// Package source fetches normalized release metadata from GitHub Releases or a
// self-hosted static manifest.
package source

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/config"
	"github.com/yxxbc/wmlUpdate/internal/httpx"
	"github.com/yxxbc/wmlUpdate/internal/release"
)

// ErrNoRelease means the source had no release eligible for the configured
// channel.
var ErrNoRelease = errors.New("no matching release found")

// discoveryTimeout bounds one metadata attempt — a release listing, a manifest
// plus its signature, or a checksum asset. It is deliberately separate from
// Download.Timeout: a trickling or stalled metadata endpoint must not pin a
// check for the download client's much longer timeout. Ordered source chains
// still try the next source after one attempt hits this bound.
const discoveryTimeout = 30 * time.Second

// Provider discovers the latest eligible release.
type Provider interface {
	Fetch(ctx context.Context) (*release.Release, error)
	Name() string
}

// New constructs the configured provider.
func New(cfg *config.Config, client *http.Client, cacheDir string) (Provider, error) {
	cache := newMetadataCache(cacheDir)
	return newProvider(cfg, cfg.Source, client, cache)
}

func newProvider(cfg *config.Config, sc config.SourceConfig, client *http.Client, cache *metadataCache) (Provider, error) {
	child := *cfg
	child.Source = sc
	common := base{cfg: &child, client: client, cache: cache, retries: cfg.Download.Retries}
	switch sc.Type {
	case "github":
		return &githubProvider{base: common}, nil
	case "static":
		return &staticProvider{base: common}, nil
	case "chain", "newest":
		chain := &chainProvider{base: common}
		for i, sourceCfg := range sc.Sources {
			provider, err := newProvider(cfg, sourceCfg, client, cache)
			if err != nil {
				return nil, fmt.Errorf("source.sources[%d]: %w", i, err)
			}
			chain.sources = append(chain.sources, provider)
		}
		if sc.Type == "newest" {
			return &newestProvider{chainProvider: chain}, nil
		}
		return chain, nil
	case "mirrors":
		return newMirrorsProvider(cfg, sc, common, client, cache)
	default:
		return nil, fmt.Errorf("unsupported source type %q", sc.Type)
	}
}

type base struct {
	cfg     *config.Config
	client  *http.Client
	cache   *metadataCache
	retries int
	// discovery overrides discoveryTimeout for tests; zero uses the constant.
	discovery time.Duration
}

// discoveryContext bounds one metadata attempt while preserving a tighter
// caller deadline.
func (b *base) discoveryContext(ctx context.Context) (context.Context, context.CancelFunc) {
	timeout := b.discovery
	if timeout <= 0 {
		timeout = discoveryTimeout
	}
	return context.WithTimeout(ctx, timeout)
}

func (b *base) fetchMetadata(ctx context.Context, rawURL string, headers map[string]string, maxBytes int64) ([]byte, error) {
	reqHeaders := make(map[string]string, len(headers)+2)
	for k, v := range headers {
		reqHeaders[k] = v
	}
	key := metadataKey(rawURL, headers)
	cached, hasCache := b.cache.get(key, rawURL, maxBytes)
	if hasCache {
		if cached.ETag != "" {
			reqHeaders["If-None-Match"] = cached.ETag
		}
		if cached.LastModified != "" {
			reqHeaders["If-Modified-Since"] = cached.LastModified
		}
	}
	body, respHeaders, status, err := httpx.GetBytes(ctx, b.client, rawURL, reqHeaders, maxBytes, b.retries)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotModified {
		if !hasCache {
			return nil, errors.New("server returned 304 but no cached metadata exists")
		}
		return cached.Body, nil
	}
	if len(body) == 0 {
		return nil, errors.New("empty metadata response")
	}
	entry := cachedResponse{
		URL:          rawURL,
		ETag:         respHeaders.Get("ETag"),
		LastModified: respHeaders.Get("Last-Modified"),
		Body:         body,
	}
	// Some origins ignore conditional headers. Skip the atomic rewrite
	// only if both the validators and the exact response bytes match.
	if hasCache && cached.ETag == entry.ETag && cached.LastModified == entry.LastModified && bytes.Equal(cached.Body, body) {
		return body, nil
	}
	if hasCache || entry.ETag != "" || entry.LastModified != "" {
		// Caching is an optimization; a read-only state directory must not make
		// checking for updates fail.
		_ = b.cache.put(key, entry)
	}
	return body, nil
}

func headerForHost(headers map[string]string, sourceHost, targetHost string) map[string]string {
	if len(headers) == 0 || !strings.EqualFold(sourceHost, targetHost) {
		return nil
	}
	out := make(map[string]string, len(headers))
	for k, v := range headers {
		out[k] = v
	}
	return out
}
