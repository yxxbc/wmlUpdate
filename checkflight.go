package wmlupdate

import (
	"context"
	"sync"

	"github.com/yxxbc/wmlUpdate/internal/engine"
)

type checkGroup struct {
	mu     sync.Mutex
	active *checkFlight
}

type checkFlight struct {
	current string
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	result  *engine.Check
	err     error
}

func (g *checkGroup) check(ctx context.Context, current string, run func(context.Context, string) (*engine.Check, error)) (*engine.Check, error) {
	if err := ctx.Err(); err != nil {
		return nil, wrapError("cancelled", err)
	}
	g.mu.Lock()
	f := g.active
	if f == nil || f.current != current {
		// A deadline or context value belonging to one caller must not
		// govern the other callers' operation.
		shared, cancel := context.WithCancel(context.Background())
		f = &checkFlight{current: current, done: make(chan struct{}), cancel: cancel}
		g.active = f
		go func(f *checkFlight) {
			defer f.cancel()
			f.result, f.err = run(shared, current)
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
		return f.result, f.err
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
		return nil, wrapError("cancelled", ctx.Err())
	}
}
