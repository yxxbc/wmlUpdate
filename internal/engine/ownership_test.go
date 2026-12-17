package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestManagerForPath(t *testing.T) {
	for _, tc := range []struct{ os, path, want string }{
		{"darwin", "/opt/homebrew/Cellar/foo/1/bin/foo", "Homebrew"},
		{"linux", "/snap/foo/current", "Snap"},
		{"linux", "/var/lib/flatpak/app/foo", "Flatpak"},
		{"linux", "/usr/bin/foo", ""},
		{"linux", "/gnu/store/hash-app", "Guix"},
		{"linux", "/data/data/com.termux/files/usr/bin/foo", "Termux"},
		{"darwin", "/opt/local/bin/foo", "MacPorts"},
		{"darwin", "/opt/sw/bin/foo", "Fink"},
		{"darwin", "/nix/store/hash/bin/foo", "Nix"},
		{"darwin", "/opt/locality/foo", ""},
		{"windows", "C:/msys64/usr/bin/foo", "MSYS2"},
		{"windows", "C:/cygwin64/bin/foo", "Cygwin"},
		{"windows", "C:/Program Files/WindowsApps/foo", "WindowsApps"},
		{"linux", "/foo/node_modules/app", "Node.js package manager"},
		{"linux", "/foo/.cargo/bin/foo", "Cargo"},
		{"linux", "/foo/pipx/venvs/foo", "pipx"},
		{"linux", "/foo/uv/tools/foo", "uv"},
		{"linux", "/foo/.asdf/installs/foo", "asdf"},
		{"linux", "/foo/mise/installs/foo", "mise"},
		{"linux", "/foo/.sdkman/candidates/foo", "SDKMAN!"},
		{"linux", "/snapshots/foo", ""},
		{"windows", `C:\Users\me\Scoop\apps\foo`, "Scoop"},
		{"windows", `C:\ProgramData\chocolatey\lib\foo`, "Chocolatey"},
		{"windows", `C:\Users\me\AppData\Local\Microsoft\WinGet\Packages\foo`, "WinGet"},
	} {
		if got := managerForPath(tc.os, tc.path); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.path, got, tc.want)
		}
	}
}

func TestManagedMutations(t *testing.T) {
	f := newFixture(t)
	f.cfg.Install.UpdatePolicy = "managed"
	e := f.engine(t)
	defer e.Close()
	ctx := t.Context()
	_, updateErr := e.Update(ctx, UpdateOptions{Force: true})
	_, rollbackErr := e.Rollback(ctx)
	_, markErr := e.MarkInstalled(ctx, "2.0.0", "")
	for _, err := range []error{updateErr, rollbackErr, markErr} {
		if CodeOf(err) != "package_managed" {
			t.Fatalf("expected package_managed, got %v", err)
		}
	}
}

func TestDisabledFetch(t *testing.T) {
	f := newFixture(t)
	f.cfg.Install.UpdatePolicy = "disabled"
	e := f.engine(t)
	defer e.Close()
	if _, err := e.Fetch(t.Context(), FetchOptions{}); CodeOf(err) != "updates_disabled" {
		t.Fatal(err)
	}
}

func TestLocalMarkers(t *testing.T) {
	for _, tc := range []struct{ file, name string }{{"conda-meta/history", "Conda"}, {"Contents/_MASReceipt/receipt", "Mac App Store"}} {
		if tc.name == "Mac App Store" && runtime.GOOS != "darwin" {
			continue
		}
		root := filepath.Join(t.TempDir(), "Test.app")
		marker := filepath.Join(root, tc.file)
		if err := os.MkdirAll(filepath.Dir(marker), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(marker, nil, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := detectOwner(t.Context(), runtime.GOOS, filepath.Join(root, "bin", "app"))
		if err != nil || got != tc.name {
			t.Fatal(got, err)
		}
	}
}

func TestLinuxQueries(t *testing.T) {
	for _, name := range []string{"dpkg", "pacman", "RPM", "apk", "XBPS", ""} {
		got, err := linuxOwner(t.Context(), []string{"/tmp/*", "/usr/bin/foo"}, func(ctx context.Context, q ownerQuery, path string) (bool, error) {
			if path != "/usr/bin/foo" || q.binary[0] != '/' {
				t.Fatal(path, q)
			}
			return q.name == name, nil
		})
		if got != name || err != nil {
			t.Fatal(got, err)
		}
	}
	_, err := linuxOwner(t.Context(), []string{"/usr/bin/foo"}, func(context.Context, ownerQuery, string) (bool, error) { return false, context.Canceled })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestNativeDpkgOwner(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux only")
	}
	if _, err := os.Stat("/usr/bin/dpkg-query"); err != nil {
		t.Skip("no dpkg-query")
	}
	got, err := detectOwner(t.Context(), "linux", "/usr/bin/dpkg-query")
	if got != "dpkg" || err != nil {
		t.Fatal(got, err)
	}
}

func TestOwnershipProbeDeadline(t *testing.T) {
	paths := []string{"/usr/bin/test"}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	want, _ := ctx.Deadline()
	_, err := linuxOwner(ctx, paths, func(probe context.Context, _ ownerQuery, _ string) (bool, error) {
		if got, ok := probe.Deadline(); !ok || !got.Equal(want) {
			t.Fatalf("host deadline lost: %v", got)
		}
		cancel()
		return true, nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	start := time.Now()
	owner, err := linuxOwner(t.Context(), paths, func(probe context.Context, _ ownerQuery, _ string) (bool, error) {
		deadline, ok := probe.Deadline()
		if !ok || deadline.Sub(start) < 15*time.Second {
			t.Fatalf("insufficient cold database budget: %v", deadline)
		}
		return true, nil
	})
	if owner != "dpkg" || err != nil {
		t.Fatal(owner, err)
	}
}
