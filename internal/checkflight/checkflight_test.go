package checkflight

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func waitWaiters(t *testing.T, g *Group[int], want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for g.Waiters() != want {
		if time.Now().After(deadline) {
			t.Fatalf("waiters = %d, want %d", g.Waiters(), want)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestCancelsWhenAllWaitersLeave(t *testing.T) {
	g := &Group[int]{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	results := make(chan error, 1)
	stopped := make(chan struct{})
	go func() {
		_, err := g.Do(ctx, "1.0.0", func(worker context.Context) (int, error) {
			<-worker.Done()
			close(stopped)
			return 0, worker.Err()
		})
		results <- err
	}()
	waitWaiters(t, g, 1)
	cancel()
	if err := <-results; !errors.Is(err, context.Canceled) {
		t.Fatalf("result = %v", err)
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("shared work survived every caller cancellation")
	}
	var calls atomic.Int32
	if _, err := g.Do(context.Background(), "1.0.0", func(context.Context) (int, error) {
		calls.Add(1)
		return 7, nil
	}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("new caller joined abandoned work: calls = %d", calls.Load())
	}
}

func TestDifferentKeysDoNotShare(t *testing.T) {
	g := &Group[int]{}
	start := make(chan struct{})
	var calls atomic.Int32
	results := make(chan int, 2)
	for _, key := range []string{"1.0.0", "2.0.0"} {
		go func(key string) {
			<-start
			v, err := g.Do(context.Background(), key, func(context.Context) (int, error) {
				calls.Add(1)
				time.Sleep(10 * time.Millisecond)
				if key == "1.0.0" {
					return 1, nil
				}
				return 2, nil
			})
			if err != nil {
				t.Errorf("%s: %v", key, err)
			}
			results <- v
		}(key)
	}
	close(start)
	got := map[int]bool{<-results: true, <-results: true}
	if calls.Load() != 2 || !got[1] || !got[2] {
		t.Fatalf("calls = %d, results = %v", calls.Load(), got)
	}
}

func TestFailureIsSharedAndNotCached(t *testing.T) {
	g := &Group[int]{}
	want := errors.New("source down")
	var calls atomic.Int32
	fail := func(context.Context) (int, error) {
		calls.Add(1)
		return 0, want
	}
	for range 3 {
		if _, err := g.Do(context.Background(), "same", fail); !errors.Is(err, want) {
			t.Fatalf("err = %v", err)
		}
	}
	if calls.Load() != 3 {
		t.Fatalf("calls = %d, want one per Do after completion", calls.Load())
	}
}
