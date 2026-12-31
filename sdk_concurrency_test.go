package wmlupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/lock"
	"github.com/yxxbc/wmlUpdate/internal/state"
)

func concurrencyFixture(t *testing.T) (*Updater, string, string) {
	t.Helper()
	root, target, server, _ := sdkFixture(t)
	stateDir := filepath.Join(root, "state")
	u, err := New(Options{
		CurrentVersion: "1.0.0",
		BaseDir:        root,
		CoalesceChecks: true,
		Config: &Config{
			AppID:    "com.example.sdk",
			Source:   SourceConfig{Type: SourceStatic, ManifestURL: server.URL + "/manifest.json"},
			Install:  InstallConfig{Type: InstallDirectory, Path: target},
			StateDir: stateDir,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(u.Close)
	return u, target, stateDir
}

// Cancelling an Apply that is blocked on another writer's lock must report
// "cancelled" (not "locked"), leave the installation untouched, and return
// promptly instead of waiting for the lock timeout.
func TestSDKApplyCancelledWhileWaitingForLock(t *testing.T) {
	u, target, stateDir := concurrencyFixture(t)
	ctx := context.Background()
	update, err := u.Check(ctx)
	if err != nil || !update.Available {
		t.Fatalf("check: update=%+v err=%v", update, err)
	}
	held, err := lock.Acquire(ctx, stateDir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	applyCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		_, err := u.Apply(applyCtx, update, ApplyOptions{})
		errc <- err
	}()
	time.Sleep(200 * time.Millisecond)
	cancelled := time.Now()
	cancel()
	select {
	case err := <-errc:
		if Code(err) != "cancelled" || !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v (code %q), want cancelled", err, Code(err))
		}
		if waited := time.Since(cancelled); waited > 2*time.Second {
			t.Fatalf("cancelled Apply took %s to return", waited)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancelled Apply kept waiting for the lock")
	}
	if body, err := os.ReadFile(filepath.Join(target, "app")); err != nil || string(body) != "v1" {
		t.Fatalf("target changed while lock was held: %q %v", body, err)
	}
}

// Two Apply calls that share one checked snapshot are serialized by the lock.
// Only the winner may write: the loser sees the installed release afterwards
// and returns up_to_date without a second swap or backup.
func TestSDKConcurrentApplyOfSameSnapshotWritesOnce(t *testing.T) {
	u, target, stateDir := concurrencyFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	update, err := u.Check(ctx)
	if err != nil || !update.Available {
		t.Fatalf("check: update=%+v err=%v", update, err)
	}
	var wg sync.WaitGroup
	results := make([]*Result, 2)
	errs := make([]error, 2)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = u.Apply(ctx, update, ApplyOptions{})
		}(i)
	}
	wg.Wait()
	updated, upToDate := 0, 0
	for i, res := range results {
		if errs[i] != nil {
			t.Fatalf("apply[%d]: %v (%s)", i, errs[i], Code(errs[i]))
		}
		switch res.Status {
		case StatusUpdated:
			updated++
			if res.PreviousVersion != "1.0.0" || res.Version != "2.0.0" {
				t.Fatalf("apply[%d] = %+v", i, res)
			}
		case StatusUpToDate:
			upToDate++
			if res.Version != "2.0.0" {
				t.Fatalf("apply[%d] = %+v", i, res)
			}
		default:
			t.Fatalf("apply[%d] status = %q", i, res.Status)
		}
	}
	if updated != 1 || upToDate != 1 {
		t.Fatalf("updated=%d up_to_date=%d, want exactly one writer", updated, upToDate)
	}
	if body, err := os.ReadFile(filepath.Join(target, "app")); err != nil || string(body) != "v2" {
		t.Fatalf("target = %q %v, want v2", body, err)
	}
	store, err := state.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Load("com.example.sdk")
	if err != nil {
		t.Fatal(err)
	}
	if st.InstalledVersion != "2.0.0" || st.Pending != nil {
		t.Fatalf("state = %+v", st)
	}
	if len(st.Backups) != 1 {
		t.Fatalf("backups = %d, want 1", len(st.Backups))
	}
}
