package wmlupdate

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/engine"
)

func waitCheckWaiters(t *testing.T, g *checkGroup, want int) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		g.mu.Lock()
		got := 0
		if g.active != nil {
			got = g.active.waiters
		}
		g.mu.Unlock()
		if got == want {
			return
		}
		select {
		case <-timeout:
			t.Fatalf("waiters = %d, want %d", got, want)
		case <-tick.C:
		}
	}
}

func TestSDKCoalescesCheckWithoutSharingCallerCancellation(t *testing.T) {
	root, _, _, manifest := sdkFixture(t)
	var requests atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		select {
		case <-release:
			_, _ = w.Write(manifest)
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	u, err := New(Options{
		CurrentVersion: "1.0.0", CoalesceChecks: true, BaseDir: root,
		Config: &Config{
			AppID:    "com.example.sdk",
			Source:   SourceConfig{Type: SourceStatic, ManifestURL: server.URL + "/manifest.json"},
			Install:  InstallConfig{Type: InstallExternal},
			StateDir: filepath.Join(root, "state"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	first, cancelFirst := context.WithCancel(ctx)
	defer cancelFirst()

	canceled := make(chan error, 1)
	go func() {
		_, err := u.Check(first)
		canceled <- err
	}()
	waitCheckWaiters(t, u.checks, 1)
	type checked struct {
		update *Update
		err    error
	}
	remaining := make(chan checked, 2)
	for range 2 {
		go func() {
			update, err := u.Check(ctx)
			remaining <- checked{update, err}
		}()
	}
	waitCheckWaiters(t, u.checks, 3)
	cancelFirst()
	if err := <-canceled; !errors.Is(err, context.Canceled) || Code(err) != "cancelled" {
		t.Fatalf("first check: %v (%s)", err, Code(err))
	}
	close(release)
	a, b := <-remaining, <-remaining
	for _, ch := range []checked{a, b} {
		if ch.err != nil || ch.update == nil || ch.update.Version != "2.0.0" {
			t.Fatalf("remaining check = %+v", ch)
		}
	}
	if a.update == b.update {
		t.Fatal("callers must not share a mutable public Update")
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
	if _, err := u.Check(ctx); err != nil || requests.Load() != 2 {
		t.Fatalf("completed flight must not cache the check, requests = %d, err = %v", requests.Load(), err)
	}
}

func TestCheckFlightCancelsWhenAllWaitersLeave(t *testing.T) {
	g := &checkGroup{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	results := make(chan error, 1)
	stopped := make(chan struct{})
	go func() {
		_, err := g.check(ctx, "1.0.0", func(worker context.Context, _ string) (*engine.Check, error) {
			<-worker.Done()
			close(stopped)
			return nil, worker.Err()
		})
		results <- err
	}()
	waitCheckWaiters(t, g, 1)
	cancel()
	if err := <-results; !errors.Is(err, context.Canceled) {
		t.Fatalf("result = %v", err)
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("shared work survived every caller cancellation")
	}
	calls := 0
	_, err := g.check(context.Background(), "1.0.0", func(_ context.Context, _ string) (*engine.Check, error) {
		calls++
		return &engine.Check{}, nil
	})
	if err != nil || calls != 1 {
		t.Fatalf("new caller joined abandoned work: calls = %d, err = %v", calls, err)
	}
}
