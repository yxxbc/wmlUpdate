// Package checkflight coalesces overlapping read-only operations that share a
// key. It is used for update checks in the SDK and the local API so a burst of
// callers does not multiply source traffic.
package checkflight

import (
	"context"
	"sync"
)

// Group coalesces overlapping calls with the same key. Concurrent callers share
// one execution; the value is delivered to every waiter and must be treated as
// read-only. Results are not cached after the flight completes.
type Group[T any] struct {
	mu     sync.Mutex
	active *flight[T]
}

type flight[T any] struct {
	key     string
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	value   T
	err     error
}

// Do runs fn for key, joining an in-flight execution with the same key. The
// first caller's context does not govern the shared work; the work is canceled
// only when every waiter has left. A caller that leaves early gets its own
// context error and does not affect the others.
func (g *Group[T]) Do(ctx context.Context, key string, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	g.mu.Lock()
	f := g.active
	if f == nil || f.key != key {
		shared, cancel := context.WithCancel(context.Background())
		f = &flight[T]{key: key, done: make(chan struct{}), cancel: cancel}
		g.active = f
		go func(f *flight[T]) {
			defer f.cancel()
			f.value, f.err = fn(shared)
			g.mu.Lock()
			if g.active == f {
				g.active = nil
			}
			close(f.done)
			g.mu.Unlock()
		}(f)
	}
	f.waiters++
	g.mu.Unlock()

	select {
	case <-f.done:
		return f.value, f.err
	case <-ctx.Done():
		g.mu.Lock()
		f.waiters--
		if f.waiters == 0 {
			if g.active == f {
				g.active = nil
			}
			f.cancel()
		}
		g.mu.Unlock()
		return zero, ctx.Err()
	}
}

// Waiters reports the number of callers attached to the active flight. It is
// used by tests and diagnostics; zero means no flight is in progress.
func (g *Group[T]) Waiters() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active == nil {
		return 0
	}
	return g.active.waiters
}
