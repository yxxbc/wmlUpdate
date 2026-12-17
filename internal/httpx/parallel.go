package httpx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// errRangeUnsupported marks a server that ignored a Range request. Callers
// fall back to the sequential resumable path.
var errRangeUnsupported = errors.New("server does not support range requests")

// errRangeResponse is shared with the sequential resume path; it marks a
// partial response whose Content-Range does not match the requested span.

// stallWatch cancels a request attempt when no bytes arrive for its timeout.
type stallWatch struct {
	last   atomic.Int64
	stopCh chan struct{}
	doneCh chan struct{}
	cancel context.CancelCauseFunc
	ctx    context.Context
}

// watchStall derives a cancellable context and a progress clock. A negative
// timeout disables the watchdog.
func watchStall(parent context.Context, timeout time.Duration) (context.Context, *stallWatch) {
	if timeout == 0 {
		timeout = defaultStallTimeout
	}
	ctx, cancel := context.WithCancelCause(parent)
	w := &stallWatch{
		cancel: cancel,
		ctx:    ctx,
		stopCh: make(chan struct{}),
		doneCh: make(chan struct{}),
	}
	if timeout < 0 {
		close(w.doneCh)
		return ctx, w
	}
	w.kick()
	interval := timeout / 4
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	go func() {
		defer close(w.doneCh)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-w.stopCh:
				return
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				if now.Sub(time.Unix(0, w.last.Load())) >= timeout {
					cancel(ErrStalled)
					return
				}
			}
		}
	}()
	return ctx, w
}

func (w *stallWatch) kick() {
	if w != nil {
		w.last.Store(time.Now().UnixNano())
	}
}

// finish stops the watchdog and reports whether it was the cancel cause.
func (w *stallWatch) finish() bool {
	if w == nil {
		return false
	}
	select {
	case <-w.stopCh:
	default:
		close(w.stopCh)
	}
	<-w.doneCh
	stalled := errors.Is(context.Cause(w.ctx), ErrStalled)
	w.cancel(context.Canceled)
	return stalled
}

type byteRange struct {
	start int64 // inclusive
	end   int64 // inclusive
}

func (r byteRange) length() int64 { return r.end - r.start + 1 }

func splitRanges(size int64, chunks int) []byteRange {
	if chunks < 1 {
		chunks = 1
	}
	if size < int64(chunks) {
		chunks = int(size)
	}
	chunk := (size + int64(chunks) - 1) / int64(chunks)
	out := make([]byteRange, 0, chunks)
	for start := int64(0); start < size; start += chunk {
		end := start + chunk - 1
		if end >= size {
			end = size - 1
		}
		out = append(out, byteRange{start: start, end: end})
	}
	return out
}

// downloadParallel fetches the artifact with bounded concurrent Range requests
// into one preallocated .part file. The caller verifies the whole file after
// this returns.
func downloadParallel(ctx context.Context, client *http.Client, opts DownloadOptions, part string) (n int64, err error) {
	if opts.ExpectedSize <= 0 {
		return 0, errors.New("parallel download requires a known size")
	}
	if err := probeRangeSupport(ctx, client, opts); err != nil {
		return 0, err
	}

	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, fmt.Errorf("open partial download: %w", err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close download: %w", closeErr)
		}
	}()
	if err := f.Truncate(opts.ExpectedSize); err != nil {
		return 0, fmt.Errorf("prepare partial download: %w", err)
	}

	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(context.Canceled)

	var done atomic.Int64
	stopProgress := make(chan struct{})
	progressDone := make(chan struct{})
	if opts.Progress != nil {
		go func() {
			defer close(progressDone)
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stopProgress:
					return
				case <-runCtx.Done():
					return
				case <-ticker.C:
					current := done.Load()
					if current > opts.ExpectedSize {
						current = opts.ExpectedSize
					}
					opts.Progress(current, opts.ExpectedSize)
				}
			}
		}()
	} else {
		close(progressDone)
	}

	workers := opts.Concurrency
	if workers > maxParallelChunks {
		workers = maxParallelChunks
	}
	// More chunks than workers lets a fast connection pick up the remainder
	// instead of waiting on the slowest single stream.
	chunks := workers * 2
	if chunks > maxParallelRanges {
		chunks = maxParallelRanges
	}
	ranges := splitRanges(opts.ExpectedSize, chunks)
	jobs := make(chan byteRange)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Reuse one block across all spans and retries assigned to this worker.
			buf := make([]byte, downloadBlockSize)
			for r := range jobs {
				if err := downloadRange(runCtx, client, opts, f, r, &done, buf); err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					cancel(err)
					return
				}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, r := range ranges {
			select {
			case jobs <- r:
			case <-runCtx.Done():
				return
			}
		}
	}()
	wg.Wait()
	close(stopProgress)
	<-progressDone

	if cause := context.Cause(runCtx); cause != nil && !errors.Is(cause, context.Canceled) {
		return done.Load(), cause
	}
	if err := ctx.Err(); err != nil {
		return done.Load(), err
	}
	if firstErr != nil {
		return done.Load(), firstErr
	}
	if err := f.Sync(); err != nil {
		return done.Load(), fmt.Errorf("sync download: %w", err)
	}
	if opts.Progress != nil {
		opts.Progress(opts.ExpectedSize, opts.ExpectedSize)
	}
	return opts.ExpectedSize, nil
}

func downloadRange(ctx context.Context, client *http.Client, opts DownloadOptions, f *os.File, r byteRange, done *atomic.Int64, buf []byte) error {
	var lastErr error
	for attempt := 0; attempt <= opts.Retries; attempt++ {
		if attempt > 0 {
			var se *StatusError
			retryAfter := time.Duration(0)
			if errors.As(lastErr, &se) {
				retryAfter = se.RetryAfter
			}
			if err := sleepBackoff(ctx, attempt, retryAfter); err != nil {
				return err
			}
		}
		n, err := downloadRangeOnce(ctx, client, opts, f, r, done, buf)
		if err == nil {
			return nil
		}
		// Rewind the progress counter so a retried span is not counted twice.
		if n > 0 {
			done.Add(-n)
		}
		lastErr = err
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, errRangeUnsupported) || errors.Is(err, errRangeResponse) {
			return err
		}
		if !retryableStatus(err) && !retryableNetworkError(err) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return err
		}
	}
	return lastErr
}

func downloadRangeOnce(ctx context.Context, client *http.Client, opts DownloadOptions, f *os.File, r byteRange, done *atomic.Int64, buf []byte) (written int64, err error) {
	ctx, watch := watchStall(ctx, opts.StallTimeout)
	defer func() {
		if watch.finish() && err != nil {
			err = fmt.Errorf("%w: no response data for %s", ErrStalled, opts.StallTimeout)
		}
	}()

	u, err := url.Parse(opts.URL)
	if err != nil {
		return 0, fmt.Errorf("parse download URL: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Accept-Encoding", "identity")
	for k, v := range opts.Headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", r.start, r.end))

	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusPartialContent:
	case http.StatusOK:
		return 0, errRangeUnsupported
	case http.StatusRequestedRangeNotSatisfiable:
		return 0, errRangeResponse
	default:
		return 0, statusErrorFromResponse(resp)
	}

	start, end, total, err := parseContentRange(resp.Header.Get("Content-Range"))
	if err != nil {
		return 0, err
	}
	if start != r.start || end != r.end || (total >= 0 && total != opts.ExpectedSize) {
		return 0, fmt.Errorf("%w: got bytes %d-%d/%d, want %d-%d/%d",
			errRangeResponse, start, end, total, r.start, r.end, opts.ExpectedSize)
	}

	offset := r.start
	remaining := r.length()
	for remaining > 0 {
		size := int64(len(buf))
		if remaining < size {
			size = remaining
		}
		n, readErr := readDownloadBlock(ctx, resp.Body, buf[:size], watch)
		if n > 0 {
			if _, werr := f.WriteAt(buf[:n], offset); werr != nil {
				return written, fmt.Errorf("write download: %w", werr)
			}
			offset += int64(n)
			written += int64(n)
			remaining -= int64(n)
			done.Add(int64(n))
		}
		if readErr == io.EOF {
			if remaining > 0 {
				return written, io.ErrUnexpectedEOF
			}
			break
		}
		if readErr != nil {
			return written, fmt.Errorf("read download: %w", readErr)
		}
	}
	return written, nil
}

// probeRangeSupport asks for the first byte and validates the response before
// committing to a multi-connection download.
func probeRangeSupport(ctx context.Context, client *http.Client, opts DownloadOptions) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	u, err := url.Parse(opts.URL)
	if err != nil {
		return fmt.Errorf("parse download URL: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Accept-Encoding", "identity")
	for k, v := range opts.Headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Range", "bytes=0-0")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusPartialContent:
		start, end, total, err := parseContentRange(resp.Header.Get("Content-Range"))
		if err != nil {
			return err
		}
		if start != 0 || end != 0 {
			return fmt.Errorf("%w: probe returned bytes %d-%d", errRangeResponse, start, end)
		}
		if total < 0 {
			return fmt.Errorf("%w: probe omitted the total size", errRangeResponse)
		}
		if total != opts.ExpectedSize {
			return fmt.Errorf("remote size %d disagrees with expected %d", total, opts.ExpectedSize)
		}
		// Drain the single probe byte so the transport can reuse the connection
		// for the first chunk instead of opening another one.
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1))
		return nil
	case http.StatusOK:
		return errRangeUnsupported
	case http.StatusRequestedRangeNotSatisfiable:
		return errRangeResponse
	default:
		return statusErrorFromResponse(resp)
	}
}

func statusErrorFromResponse(resp *http.Response) error {
	body, _ := readLimited(resp.Body, 8<<10)
	return &StatusError{
		StatusCode: resp.StatusCode,
		Status:     resp.Status,
		URL:        redactURL(resp.Request.URL),
		Body:       strings.TrimSpace(string(body)),
		RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
	}
}

// parseContentRange parses "bytes start-end/total"; total is -1 when unknown.
func parseContentRange(value string) (start, end, total int64, err error) {
	v := strings.TrimSpace(value)
	if !strings.HasPrefix(v, "bytes ") {
		return 0, 0, 0, fmt.Errorf("%w: malformed Content-Range %q", errRangeResponse, value)
	}
	v = strings.TrimPrefix(v, "bytes ")
	slash := strings.IndexByte(v, '/')
	if slash < 0 {
		return 0, 0, 0, fmt.Errorf("%w: malformed Content-Range %q", errRangeResponse, value)
	}
	span, totalText := v[:slash], v[slash+1:]
	dash := strings.IndexByte(span, '-')
	if dash < 0 {
		return 0, 0, 0, fmt.Errorf("%w: malformed Content-Range %q", errRangeResponse, value)
	}
	start, err = strconv.ParseInt(span[:dash], 10, 64)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("%w: malformed Content-Range %q", errRangeResponse, value)
	}
	end, err = strconv.ParseInt(span[dash+1:], 10, 64)
	if err != nil || end < start {
		return 0, 0, 0, fmt.Errorf("%w: malformed Content-Range %q", errRangeResponse, value)
	}
	total = -1
	if totalText != "*" {
		total, err = strconv.ParseInt(totalText, 10, 64)
		if err != nil || total < end+1 {
			return 0, 0, 0, fmt.Errorf("%w: malformed Content-Range %q", errRangeResponse, value)
		}
	}
	return start, end, total, nil
}
