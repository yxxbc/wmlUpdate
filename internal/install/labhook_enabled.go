//go:build wmlab

package install

import (
	"os"
	"strings"
	"time"
)

// labPoint blocks at a named transaction boundary when WML_LAB_SYNC selects it.
// It exists only in binaries built with -tags wmlab so the released binary
// never includes test synchronization.
func labPoint(name string) {
	selected := strings.TrimSpace(os.Getenv("WML_LAB_SYNC"))
	if selected == "" || selected != name {
		return
	}
	marker := strings.TrimSpace(os.Getenv("WML_LAB_SYNC_FILE"))
	if marker == "" {
		return
	}
	tmp := marker + ".tmp"
	if err := os.WriteFile(tmp, []byte(name+"\n"), 0o600); err == nil {
		_ = os.Rename(tmp, marker)
	}
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
}
