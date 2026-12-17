package sign

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestFingerprint(t *testing.T) {
	pub := ed25519.PublicKey(bytes.Repeat([]byte{0x42}, ed25519.PublicKeySize))
	sum := sha256.Sum256(pub)
	want := hex.EncodeToString(sum[:])
	if got := Fingerprint(pub); got != want || len(got) != 64 {
		t.Fatalf("Fingerprint = %q, want %q", got, want)
	}
}

func TestPrivateKeyPermissionWarning(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "signing-key.pem")
	if err := os.WriteFile(path, []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := PrivateKeyPermissionWarning(path); got != "" {
		t.Fatalf("0600 key warned: %q", got)
	}
	if got := PrivateKeyPermissionWarning(""); got != "" {
		t.Fatalf("empty path warned: %q", got)
	}
	if got := PrivateKeyPermissionWarning(filepath.Join(dir, "missing.pem")); got != "" {
		t.Fatalf("missing path warned: %q", got)
	}
	if got := PrivateKeyPermissionWarning(dir); got != "" {
		t.Fatalf("directory warned: %q", got)
	}

	if runtime.GOOS == "windows" {
		return
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	got := PrivateKeyPermissionWarning(path)
	if got == "" || !strings.Contains(got, "600") || !strings.Contains(got, "0644") {
		t.Fatalf("0644 key warning = %q", got)
	}
}
