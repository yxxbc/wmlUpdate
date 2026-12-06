package wmlupdate

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/yxxbc/wmlUpdate/internal/delta"
	"github.com/yxxbc/wmlUpdate/internal/deltaindex"
	"github.com/yxxbc/wmlUpdate/internal/manifest"
)

func TestSDKDeltaOptInAndFullFallback(t *testing.T) {
	const baseName = "app-1.0.0-linux-amd64"
	base := make([]byte, 512<<10)
	if _, err := rand.Read(base); err != nil {
		t.Fatal(err)
	}
	target := bytes.Clone(base)
	copy(target[len(target)/2:], bytes.Repeat([]byte("upgraded"), 128))
	var patch bytes.Buffer
	if err := delta.Build(t.Context(), bytes.NewReader(base), bytes.NewReader(target), int64(len(base)), int64(len(target)), &patch); err != nil {
		t.Fatal(err)
	}
	if patch.Len() >= len(target)*3/4 {
		t.Fatalf("test delta is too large: %d", patch.Len())
	}
	hash := func(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw := newestManifest(t, "1.2.0", "stable", "full", "linux", "amd64", string(target))
	index, err := json.Marshal(deltaindex.Index{SchemaVersion: 1, AppID: "com.example.newest", Channel: "stable", Version: "1.2.0",
		Entries: []deltaindex.Entry{{From: "1.0.0", BaseName: baseName, BaseSHA256: hash(base), TargetSHA256: hash(target),
			URL: "patch", SHA256: hash(patch.Bytes()), Size: int64(patch.Len()), Format: delta.Format}},
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name                                             string
		enabled, badSignature, missingBase, corruptPatch bool
		indexCalls, patchCalls, fullCalls                int32
	}{
		{"disabled", false, false, false, false, 0, 0, 1},
		{"skips an intermediate release", true, false, false, false, 1, 1, 0},
		{"unsigned sidecar falls back", true, true, false, false, 1, 0, 1},
		{"missing base falls back", true, false, true, false, 1, 0, 1},
		{"damaged patch falls back", true, false, false, true, 1, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var idx, inc, full atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/manifest.json":
					_, _ = w.Write(raw)
				case "/manifest.json.sig":
					_, _ = fmt.Fprint(w, manifest.Sign(raw, priv))
				case "/manifest.json.deltas.json":
					idx.Add(1)
					_, _ = w.Write(index)
				case "/manifest.json.deltas.json.sig":
					sig := manifest.Sign(index, priv)
					if tc.badSignature {
						sig = manifest.Sign(raw, priv)
					}
					_, _ = fmt.Fprint(w, sig)
				case "/patch":
					inc.Add(1)
					b := bytes.Clone(patch.Bytes())
					if tc.corruptPatch {
						b[len(b)-1] ^= 1
					}
					_, _ = w.Write(b)
				case "/full":
					full.Add(1)
					_, _ = w.Write(target)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(s.Close)
			dir := t.TempDir()
			if !tc.missingBase {
				d := filepath.Join(dir, "downloads")
				if err := os.MkdirAll(d, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(d, hash(base)+"__"+baseName), base, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			u, err := New(Options{CurrentVersion: "1.0.0", Platform: &Platform{OS: "linux", Arch: "amd64"}, Config: &Config{
				AppID: "com.example.newest", Channel: "stable", StateDir: dir, Source: staticNewest(s, "/manifest.json"),
				Install:  InstallConfig{Type: InstallExternal},
				Security: SecurityConfig{PublicKey: base64.StdEncoding.EncodeToString(pub)},
				Download: DownloadConfig{EnableDelta: tc.enabled},
			}})
			if err != nil {
				t.Fatal(err)
			}
			defer u.Close()
			up, err := u.Check(t.Context())
			if err != nil || !up.Available {
				t.Fatalf("check: %+v %v", up, err)
			}
			if idx.Load() != 0 {
				t.Fatal("check should not query optional delta metadata")
			}
			res, err := u.Apply(t.Context(), up, ApplyOptions{})
			if err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(res.ArtifactPath)
			if err != nil || !bytes.Equal(got, target) {
				t.Fatal("wrong reconstructed artifact", err)
			}
			if idx.Load() != tc.indexCalls || inc.Load() != tc.patchCalls || full.Load() != tc.fullCalls {
				t.Fatalf("index/patch/full = %d/%d/%d", idx.Load(), inc.Load(), full.Load())
			}
		})
	}
}
