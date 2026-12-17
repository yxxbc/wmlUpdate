package engine

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"testing"
)

func TestIsIOError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "path error", err: &os.PathError{Op: "open", Path: "x", Err: os.ErrPermission}, want: true},
		{name: "link error", err: &os.LinkError{Op: "rename", Old: "a", New: "b", Err: os.ErrExist}, want: true},
		{name: "syscall error", err: &os.SyscallError{Syscall: "write", Err: syscall.EIO}, want: true},
		{name: "wrapped enospc", err: fmt.Errorf("insufficient disk space: %w", syscall.ENOSPC), want: true},
		{name: "protocol error", err: errors.New("malformed Content-Range"), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isIOError(tc.err); got != tc.want {
				t.Fatalf("isIOError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
