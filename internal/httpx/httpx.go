// Package httpx provides a hardened HTTP client, bounded retries and resumable
// downloads for the updater.
package httpx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/bufcopy"
	"github.com/yxxbc/wmlUpdate/internal/diskspace"
)

// Policy constrains outbound requests.
type Policy struct {
	UserAgent     string
	AllowInsecure bool
	AllowedHosts  []string
	MaxRedirects  int
	// Proxy overrides HTTP(S)_PROXY. Supported schemes: http, https, socks5,
	// socks5h. An invalid value falls back to the environment.
	Proxy string
}

// NewClient builds a client with scheme, host and redirect enforcement.
func NewClient(timeout time.Duration, policy Policy) *http.Client {
	if policy.MaxRedirects <= 0 {
		policy.MaxRedirects = 10
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 32
	transport.MaxIdleConnsPerHost = maxParallelChunks
	transport.IdleConnTimeout = 90 * time.Second
	transport.TLSHandshakeTimeout = 15 * time.Second
	transport.ResponseHeaderTimeout = 30 * time.Second
	if policy.Proxy != "" {
		if proxyURL, err := url.Parse(policy.Proxy); err == nil && proxyURL.Host != "" {
			transport.Proxy = http.ProxyURL(proxyURL)
		}
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: &policyTransport{base: transport, policy: policy},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= policy.MaxRedirects {
				return fmt.Errorf("stopped after %d redirects", policy.MaxRedirects)
			}
			return nil
		},
	}
}

type policyTransport struct {
	base   *http.Transport
	policy Policy
}

// http.Client only calls this optional method on its outer transport.
func (t *policyTransport) CloseIdleConnections() { t.base.CloseIdleConnections() }

func (t *policyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := CheckURL(req.URL, t.policy); err != nil {
		return nil, err
	}
	if t.policy.UserAgent != "" && req.Header.Get("User-Agent") == "" {
		req = req.Clone(req.Context())
		req.Header.Set("User-Agent", t.policy.UserAgent)
	}
	return t.base.RoundTrip(req)
}

// CheckURL enforces allowed schemes and hosts.
func CheckURL(u *url.URL, policy Policy) error {
	if u == nil {
		return errors.New("empty URL")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !policy.AllowInsecure && !isLoopbackHost(u.Hostname()) {
			return fmt.Errorf("refusing insecure HTTP URL %q (set security.allow_insecure_http for a trusted network)", redactURL(u))
		}
	default:
		return fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
	if len(policy.AllowedHosts) > 0 && !hostAllowed(u, policy.AllowedHosts) {
		return fmt.Errorf("host %q is not in security.allowed_hosts", u.Host)
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func hostAllowed(u *url.URL, allowed []string) bool {
	host := strings.ToLower(u.Host)
	name := strings.ToLower(u.Hostname())
	for _, entry := range allowed {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry == "" {
			continue
		}
		if entry == host || entry == name {
			return true
		}
		if strings.HasPrefix(entry, "*.") {
			suffix := entry[1:] // ".example.com"
			if strings.HasSuffix(name, suffix) && name != strings.TrimPrefix(suffix, ".") {
				return true
			}
		}
	}
	return false
}

func redactURL(u *url.URL) string {
	copy := *u
	copy.User = nil
	copy.RawQuery = ""
	copy.Fragment = ""
	return copy.String()
}

// StatusError is returned for non-successful HTTP responses.
type StatusError struct {
	StatusCode int
	Status     string
	RetryAfter time.Duration
	Body       string
	URL        string
}

func (e *StatusError) Error() string {
	if e.Body != "" {
		return fmt.Sprintf("HTTP %s from %s: %s", e.Status, e.URL, e.Body)
	}
	return fmt.Sprintf("HTTP %s from %s", e.Status, e.URL)
}

// GetBytes performs a retrying GET and returns the body, response headers and
// status. A 304 is returned to the caller with nil body.
func GetBytes(ctx context.Context, client *http.Client, rawURL string, headers map[string]string, maxBytes int64, retries int) ([]byte, http.Header, int, error) {
	if maxBytes <= 0 {
		maxBytes = 8 << 20
	}
	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		if attempt > 0 {
			retryAfter := time.Duration(0)
			var se *StatusError
			if errors.As(lastErr, &se) {
				retryAfter = se.RetryAfter
			}
			if err := sleepBackoff(ctx, attempt, retryAfter); err != nil {
				return nil, nil, 0, err
			}
		}
		body, respHeaders, status, err := getBytesAttempt(ctx, client, rawURL, headers, maxBytes)
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, 0, ctx.Err()
			}
			lastErr = err
			var se *StatusError
			if errors.As(err, &se) {
				if !retryableStatus(se) {
					return nil, respHeaders, status, se
				}
				continue
			}
			if errors.Is(err, ErrStalled) || errors.Is(err, io.ErrUnexpectedEOF) || retryableNetworkError(err) {
				continue
			}
			return nil, respHeaders, status, err
		}
		if status == http.StatusNotModified {
			return nil, respHeaders, status, nil
		}
		return body, respHeaders, status, nil
	}
	return nil, nil, 0, lastErr
}

// getBytesAttempt performs one GET with a no-progress watchdog. The caller
// decides whether an error is retryable.
func getBytesAttempt(ctx context.Context, client *http.Client, rawURL string, headers map[string]string, maxBytes int64) (body []byte, respHeaders http.Header, status int, err error) {
	ctx, watch := watchStall(ctx, 0)
	defer func() {
		if watch.finish() && err != nil {
			err = fmt.Errorf("%w: metadata request made no progress for %s", ErrStalled, defaultStallTimeout)
		}
	}()
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("parse URL: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("create request: %w", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		return nil, resp.Header, resp.StatusCode, nil
	}
	body, readErr := readLimited(&kickReader{r: resp.Body, w: watch}, maxBytes)
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if readErr != nil {
			return nil, resp.Header, resp.StatusCode, readErr
		}
		return body, resp.Header, resp.StatusCode, nil
	}
	se := &StatusError{
		StatusCode: resp.StatusCode,
		Status:     resp.Status,
		RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
		Body:       strings.TrimSpace(string(body)),
		URL:        redactURL(resp.Request.URL),
	}
	if len(se.Body) > 4096 {
		se.Body = se.Body[:4096]
	}
	return nil, resp.Header, resp.StatusCode, se
}

type kickReader struct {
	r io.Reader
	w *stallWatch
}

func (k *kickReader) Read(p []byte) (int, error) {
	n, err := k.r.Read(p)
	if n > 0 {
		k.w.kick()
	}
	return n, err
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("response exceeds %d bytes", limit)
	}
	return body, nil
}

func retryableStatus(err error) bool {
	var se *StatusError
	if !errors.As(err, &se) {
		return false
	}
	switch se.StatusCode {
	case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func retryableNetworkError(err error) bool {
	if errors.Is(err, ErrStalled) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr)
}

func sleepBackoff(ctx context.Context, attempt int, retryAfter time.Duration) error {
	if retryAfter <= 0 {
		base := 300 * time.Millisecond
		maxDelay := 8 * time.Second
		d := base << min(attempt-1, 5)
		if d > maxDelay {
			d = maxDelay
		}
		jitter := time.Duration(rand.Int64N(int64(d/2 + 1)))
		retryAfter = d/2 + jitter
	}
	timer := time.NewTimer(retryAfter)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func parseRetryAfter(v string) time.Duration {
	const cap = 60 * time.Second
	var d time.Duration
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && secs >= 0 {
		d = time.Duration(secs) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = time.Until(t)
	}
	if d > cap {
		d = cap
	}
	if d < 0 {
		return 0
	}
	return d
}

// DownloadOptions configures Download.
type DownloadOptions struct {
	URL            string
	Headers        map[string]string
	Dest           string
	ExpectedSHA256 string
	ExpectedSize   int64
	MaxBytes       int64
	Retries        int
	// Concurrency enables bounded parallel Range requests for large artifacts.
	// Values below two keep the sequential resumable path.
	Concurrency int
	// StallTimeout aborts an attempt when no response bytes arrive for this
	// long. Zero selects defaultStallTimeout; a negative value disables it.
	StallTimeout time.Duration
	Progress     func(current, total int64)
	// AllowUnverified permits a download without a digest. This exists only
	// for the explicitly opt-in security.allow_unverified_assets mode.
	AllowUnverified bool
}

// ErrChecksum identifies an artifact that does not match its expected digest.
var ErrChecksum = errors.New("checksum mismatch")

// ErrStalled reports a transfer that stopped making progress.
var ErrStalled = errors.New("download stalled")

const (
	defaultStallTimeout = 60 * time.Second
	downloadBlockSize   = 64 << 10
	// Parallel transfers only pay off above this size; smaller artifacts stay
	// on the sequential path to avoid extra requests and connections.
	parallelMinSize   = 4 << 20
	maxParallelChunks = 8
	maxParallelRanges = 16
)

// Download fetches URL to Dest, resuming a .part file when possible. The final
// file is only visible after size and SHA-256 verification succeed.
func Download(ctx context.Context, client *http.Client, opts DownloadOptions) (int64, error) {
	if opts.ExpectedSize < 0 {
		return 0, errors.New("negative artifact size")
	}
	if opts.Dest == "" {
		return 0, errors.New("download destination is empty")
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = 2 << 30
	}
	if opts.ExpectedSize > opts.MaxBytes {
		return 0, fmt.Errorf("artifact size %d exceeds max_bytes %d", opts.ExpectedSize, opts.MaxBytes)
	}
	if opts.ExpectedSHA256 != "" {
		opts.ExpectedSHA256 = strings.ToLower(strings.TrimSpace(opts.ExpectedSHA256))
		if len(opts.ExpectedSHA256) != sha256.Size*2 {
			return 0, errors.New("expected SHA-256 must be 64 hex characters")
		}
		if _, err := hex.DecodeString(opts.ExpectedSHA256); err != nil {
			return 0, errors.New("expected SHA-256 is not hexadecimal")
		}
	} else if !opts.AllowUnverified {
		return 0, errors.New("refusing download without an expected SHA-256")
	}
	if err := os.MkdirAll(filepath.Dir(opts.Dest), 0o700); err != nil {
		return 0, fmt.Errorf("create download directory: %w", err)
	}
	part := opts.Dest + ".part"
	if fi, err := os.Lstat(part); err == nil && !fi.Mode().IsRegular() {
		return 0, errors.New("refusing non-regular partial download")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, fmt.Errorf("inspect partial download: %w", err)
	}
	if opts.ExpectedSize > 0 {
		opts.MaxBytes = opts.ExpectedSize
	}

	if opts.ExpectedSize > 0 {
		if info, err := os.Stat(part); err == nil && info.Size() == opts.ExpectedSize {
			if err := verifyFile(ctx, part, opts.ExpectedSHA256, opts.ExpectedSize, opts.AllowUnverified); err == nil {
				if err := ctx.Err(); err != nil {
					return info.Size(), err
				}
				if err := os.Rename(part, opts.Dest); err != nil {
					return info.Size(), fmt.Errorf("finalize download: %w", err)
				}
				return info.Size(), nil
			} else if !errors.Is(err, ErrChecksum) {
				return info.Size(), err
			}
			_ = os.Remove(part)
		}
	}

	// Parallel ranges only start from a clean slate: an existing partial file
	// belongs to the sequential resume path, whose byte layout is authoritative.
	useParallel := opts.Concurrency > 1 && opts.ExpectedSize >= parallelMinSize
	if useParallel {
		if info, err := os.Stat(part); err == nil && info.Size() > 0 {
			useParallel = false
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			useParallel = false
		}
	}

	var lastErr error
	var downloaded int64
	restartedFromZero := false
	for attempt := 0; attempt <= opts.Retries; attempt++ {
		if attempt > 0 {
			retryAfter := time.Duration(0)
			var se *StatusError
			if errors.As(lastErr, &se) {
				retryAfter = se.RetryAfter
			}
			if err := sleepBackoff(ctx, attempt, retryAfter); err != nil {
				return downloaded, err
			}
		}
		partInfo, _ := os.Stat(part)
		var n int64
		var err error
		if opts.ExpectedSize > 0 {
			var existing int64
			if partInfo != nil && partInfo.Size() <= opts.ExpectedSize {
				existing = partInfo.Size()
			}
			if err := diskspace.Check(filepath.Dir(part), uint64(opts.ExpectedSize-existing)); err != nil {
				return existing, err
			}
		}
		if useParallel {
			n, err = downloadParallel(ctx, client, opts, part)
			if err != nil {
				// A failed parallel attempt leaves a sparse file with unknown
				// holes; drop it and finish this attempt on the restart-safe
				// sequential path.
				useParallel = false
				_ = os.Remove(part)
				if ctx.Err() != nil {
					return n, ctx.Err()
				}
				n, err = downloadOnce(ctx, client, opts, part)
			}
		} else {
			n, err = downloadOnce(ctx, client, opts, part)
		}
		downloaded = n
		if err == nil {
			if err = verifyFile(ctx, part, opts.ExpectedSHA256, opts.ExpectedSize, opts.AllowUnverified); err == nil {
				lastErr = nil
				break
			}
		}
		lastErr = err
		if ctx.Err() != nil {
			return downloaded, ctx.Err()
		}
		var se *StatusError
		badPartial := errors.Is(err, errRangeResponse) || errors.Is(err, ErrChecksum) ||
			(errors.As(err, &se) && se.StatusCode == http.StatusRequestedRangeNotSatisfiable)
		if !restartedFromZero && partInfo != nil && partInfo.Size() > 0 && badPartial {
			// One bounded clean attempt repairs stale local bytes or an unusable Range
			// response, even when the caller configured no network retries.
			restartedFromZero = true
			_ = os.Remove(part)
			attempt--
			continue
		}
		if errors.Is(err, ErrChecksum) || errors.Is(err, io.ErrUnexpectedEOF) {
			if errors.Is(err, ErrChecksum) || opts.ExpectedSHA256 == "" {
				_ = os.Remove(part)
			}
			continue
		}
		if !retryableStatus(err) && !retryableNetworkError(err) {
			return downloaded, err
		}
	}
	if lastErr != nil {
		return downloaded, lastErr
	}
	if err := ctx.Err(); err != nil {
		return downloaded, err
	}
	if err := os.Rename(part, opts.Dest); err != nil {
		return downloaded, fmt.Errorf("finalize download: %w", err)
	}
	if opts.Progress != nil && opts.ExpectedSize <= 0 {
		opts.Progress(downloaded, downloaded)
	}
	return downloaded, nil
}

var errRangeResponse = errors.New("invalid download range response")

// contentRange validates a single byte range before any part is appended.
func contentRange(header string, offset, contentLength, expectedSize, maxBytes int64) (int64, error) {
	if !strings.HasPrefix(header, "bytes ") {
		return 0, errRangeResponse
	}
	bounds, totalStr, hasTotal := strings.Cut(strings.TrimPrefix(header, "bytes "), "/")
	startStr, endStr, hasBounds := strings.Cut(bounds, "-")
	start, e1 := strconv.ParseInt(startStr, 10, 64)
	end, e2 := strconv.ParseInt(endStr, 10, 64)
	total, e3 := strconv.ParseInt(totalStr, 10, 64)
	if !hasTotal || !hasBounds || e1 != nil || e2 != nil || e3 != nil ||
		offset <= 0 || start != offset || end < start || end >= total || total > maxBytes ||
		(expectedSize > 0 && expectedSize != total) || (contentLength >= 0 && contentLength != end-start+1) {
		return 0, errRangeResponse
	}
	return total, nil
}

// Combine small network reads into one file write. Renew the watchdog on
// every fragment, not only once a block fills. Return partial data on error
// so sequential retries resume from the last bytes actually received.
func readDownloadBlock(ctx context.Context, body io.Reader, buf []byte, watch *stallWatch) (int, error) {
	start := time.Now()
	used, empty := 0, 0
	for used < len(buf) {
		if err := ctx.Err(); err != nil {
			return used, err
		}
		n, err := body.Read(buf[used:])
		if n > 0 {
			used += n
			empty = 0
			watch.kick()
		}
		if err != nil {
			return used, err
		}
		if n == 0 {
			empty++
			if empty >= 100 {
				return used, io.ErrNoProgress
			}
		}
		if used > 0 && time.Since(start) >= 100*time.Millisecond {
			break
		}
	}
	return used, nil
}

func downloadOnce(ctx context.Context, client *http.Client, opts DownloadOptions, part string) (_ int64, err error) {
	ctx, watch := watchStall(ctx, opts.StallTimeout)
	defer func() {
		if watch.finish() && err != nil {
			err = fmt.Errorf("%w: no response data for %s", ErrStalled, opts.StallTimeout)
		}
	}()
	var offset int64
	if info, err := os.Stat(part); err == nil {
		offset = info.Size()
		if offset > opts.MaxBytes {
			_ = os.Remove(part)
			offset = 0
		}
	}
	u, err := url.Parse(opts.URL)
	if err != nil {
		return offset, fmt.Errorf("parse download URL: %w", err)
	}
	headers := make(map[string]string, len(opts.Headers)+3)
	for k, v := range opts.Headers {
		headers[k] = v
	}
	headers["Accept-Encoding"] = "identity"
	if offset > 0 {
		headers["Range"] = fmt.Sprintf("bytes=%d-", offset)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return offset, fmt.Errorf("create request: %w", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return offset, err
	}
	defer resp.Body.Close()

	var rangeTotal int64
	switch resp.StatusCode {
	case http.StatusOK:
		if offset > 0 {
			offset = 0 // server ignored Range
		}
	case http.StatusPartialContent:
		rangeTotal, err = contentRange(resp.Header.Get("Content-Range"), offset, resp.ContentLength, opts.ExpectedSize, opts.MaxBytes)
		if err != nil {
			return offset, err
		}
	case http.StatusRequestedRangeNotSatisfiable:
		_ = os.Remove(part)
		return 0, &StatusError{StatusCode: resp.StatusCode, Status: resp.Status, URL: redactURL(u), RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
	case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		body, _ := readLimited(resp.Body, 8<<10)
		return offset, &StatusError{StatusCode: resp.StatusCode, Status: resp.Status, URL: redactURL(u), Body: strings.TrimSpace(string(body)), RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After"))}
	default:
		body, _ := readLimited(resp.Body, 8<<10)
		return offset, &StatusError{StatusCode: resp.StatusCode, Status: resp.Status, URL: redactURL(u), Body: strings.TrimSpace(string(body))}
	}

	total := opts.ExpectedSize
	if total == 0 {
		total = rangeTotal
	}
	if total == 0 && resp.ContentLength >= 0 {
		total = offset + resp.ContentLength
	}
	if total > opts.MaxBytes {
		return offset, fmt.Errorf("artifact size %d exceeds max_bytes %d", total, opts.MaxBytes)
	}

	if opts.ExpectedSize == 0 && total > offset {
		if err := diskspace.Check(filepath.Dir(part), uint64(total-offset)); err != nil {
			return offset, err
		}
	}
	flags := os.O_CREATE | os.O_WRONLY
	if offset > 0 {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(part, flags, 0o600)
	if err != nil {
		return offset, fmt.Errorf("open partial download: %w", err)
	}

	buf := make([]byte, downloadBlockSize)
	written := offset
	lastProgress := time.Now()
	var copyErr error
	for {
		n, readErr := readDownloadBlock(ctx, resp.Body, buf, watch)
		if n > 0 {
			if int64(n) > opts.MaxBytes-written {
				copyErr = fmt.Errorf("download exceeds max_bytes %d", opts.MaxBytes)
				break
			}
			if _, err := f.Write(buf[:n]); err != nil {
				copyErr = fmt.Errorf("write download: %w", err)
				break
			}
			written += int64(n)
			if opts.Progress != nil && (time.Since(lastProgress) > 100*time.Millisecond || written == total) {
				opts.Progress(written, total)
				lastProgress = time.Now()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			copyErr = fmt.Errorf("read download: %w", readErr)
			break
		}
	}
	if err := f.Sync(); err != nil && copyErr == nil {
		copyErr = fmt.Errorf("sync download: %w", err)
	}
	if err := f.Close(); err != nil && copyErr == nil {
		copyErr = fmt.Errorf("close download: %w", err)
	}
	if copyErr != nil {
		return written, copyErr
	}
	if total > 0 && written != total {
		return written, fmt.Errorf("downloaded %d bytes, expected %d: %w", written, total, io.ErrUnexpectedEOF)
	}
	return written, nil
}

func verifyFile(ctx context.Context, path, expectedSHA256 string, expectedSize int64, allowUnverified bool) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat download: %w", err)
	}
	if expectedSize > 0 && info.Size() != expectedSize {
		return fmt.Errorf("size mismatch: got %d, want %d", info.Size(), expectedSize)
	}
	if expectedSHA256 == "" {
		if allowUnverified {
			return nil
		}
		return errors.New("no expected SHA-256 available; refusing unverified artifact")
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open download for verification: %w", err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := bufcopy.CopyContext(ctx, h, f); err != nil {
		return fmt.Errorf("hash download: %w", err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, expectedSHA256) {
		return fmt.Errorf("%w: got %s, want %s", ErrChecksum, got, expectedSHA256)
	}
	return nil
}
