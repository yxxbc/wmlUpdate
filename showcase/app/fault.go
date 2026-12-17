package main

import (
	"fmt"
	"os"
	"path/filepath"
)

// runFaultInstall is the deliberately failing installer used by the recovery
// drill scenarios. It runs in a child process created by WML Core's command
// install strategy and always exits non-zero.
func runFaultInstall(mode, target string) {
	switch mode {
	case "corrupt":
		_ = os.MkdirAll(target, 0o755)
		_ = os.WriteFile(filepath.Join(target, "VERSION"), []byte("corrupted\n"), 0o644)
	case "fail":
		// Leave the previous install untouched.
	default:
		fmt.Fprintf(os.Stderr, "unknown showcase fault mode %q\n", mode)
	}
}
