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

	"github.com/yxxbc/wmlUpdate/internal/checkflight"
	"github.com/yxxbc/wmlUpdate/internal/engine"
)

func waitCheckWaiters(t *testing.T, g *checkflight.Group[*engine.Check], want int) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		got := g.Waiters()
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

// When every waiter leaves, the shared work is canceled instead of running on
// unattended, and a later caller starts a fresh flight rather than joining it.
func TestCheckflightCancelsSharedFlightWhenLastWaiterLeaves(t *testing.T) {
	g := &checkflight.Group[int]{}
	var calls atomic.Int32
	var sharedCancelled atomic.Bool
	started := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		_, err := g.Do(ctx, "key", func(ctx context.Context) (int, error) {
			if calls.Add(1) == 1 {
				close(started)
			}
			<-ctx.Done()
			sharedCancelled.Store(true)
			return 0, ctx.Err()
		})
		errc <- err
	}()
	<-started
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter error = %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !sharedCancelled.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !sharedCancelled.Load() {
		t.Fatal("shared flight kept running after its last waiter left")
	}
	if got := g.Waiters(); got != 0 {
		t.Fatalf("waiters = %d after last cancellation, want 0", got)
	}
	value, err := g.Do(context.Background(), "key", func(context.Context) (int, error) { return 7, nil })
	if err != nil || value != 7 {
		t.Fatalf("fresh flight = %d, %v", value, err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("shared work calls = %d, want 1", got)
	}
}
