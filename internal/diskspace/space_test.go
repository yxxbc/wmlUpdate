package diskspace

import (
	"errors"
	"math"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

func TestBudget(t *testing.T) {
	dir := t.TempDir()
	if err := Check(filepath.Join(dir, "unavailable"), 1024); err != nil {
		t.Fatal(err)
	}
	b := Budget{checked: true, remaining: 15}
	if err := b.Consume(dir, 10); err != nil || b.remaining != 5 {
		t.Fatalf("budget: %+v %v", b, err)
	}
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("capacity unavailable")
	}
	if err := Check(dir, 1); err != nil {
		t.Fatal(err)
	}
	if err := b.Consume(dir, math.MaxUint64); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("expected ENOSPC: %v", err)
	}
}
