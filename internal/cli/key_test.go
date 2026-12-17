package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/yxxbc/wmlUpdate/internal/sign"
)

func TestKeygenFingerprintAndSignPermissionWarning(t *testing.T) {
	dir := t.TempDir()
	a := newApp()
	var out, errOut bytes.Buffer
	a.root.SetOut(&out)
	a.root.SetErr(&errOut)
	a.root.SetArgs([]string{"keygen", "--out-dir", dir})
	if err := a.root.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("keygen: %v", err)
	}
	var keyPath, pubPath, fingerprint string
	for _, line := range strings.Split(out.String(), "\n") {
		switch {
		case strings.HasPrefix(line, "Private key: "):
			keyPath = strings.TrimPrefix(line, "Private key: ")
		case strings.HasPrefix(line, "Public key:  "):
			pubPath = strings.TrimPrefix(line, "Public key:  ")
		case strings.HasPrefix(line, "Public key fingerprint (SHA-256): "):
			fingerprint = strings.TrimPrefix(line, "Public key fingerprint (SHA-256): ")
		}
	}
	if keyPath == "" || pubPath == "" || fingerprint == "" {
		t.Fatalf("keygen output missing fields:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "local-only (L0)") {
		t.Fatalf("keygen output missing recovery note:\n%s", out.String())
	}
	pubData, err := os.ReadFile(pubPath)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := sign.ParsePublicKey(pubData)
	if err != nil {
		t.Fatal(err)
	}
	if fingerprint != sign.Fingerprint(pub) {
		t.Fatalf("fingerprint = %q, want %q", fingerprint, sign.Fingerprint(pub))
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(keyPath, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	input := filepath.Join(dir, "release.txt")
	if err := os.WriteFile(input, []byte("release bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	signApp := newApp()
	var signOut, signErr bytes.Buffer
	signApp.root.SetOut(&signOut)
	signApp.root.SetErr(&signErr)
	signApp.root.SetArgs([]string{"sign", input, "--key", keyPath})
	if err := signApp.root.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("sign: %v", err)
	}
	if runtime.GOOS != "windows" && !strings.Contains(signErr.String(), "warning:") {
		t.Fatalf("expected permission warning, stderr = %q", signErr.String())
	}
	if runtime.GOOS == "windows" && signErr.Len() != 0 {
		t.Fatalf("unexpected Windows warning: %q", signErr.String())
	}
}
