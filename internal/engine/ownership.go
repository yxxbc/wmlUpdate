package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// ManagedError describes a blocked operation without prescribing a command.
type ManagedError struct{ Manager string }

func (e *ManagedError) Error() string {
	return fmt.Sprintf("installation managed by %s; update through that manager", e.Manager)
}

// ManagerInfo separates the stable matching ID from the existing display name.
type ManagerInfo struct {
	ID   string
	Name string
}

var canonicalManagerIDs = map[string]string{
	"Homebrew":                "homebrew",
	"Snap":                    "snap",
	"Flatpak":                 "flatpak",
	"Nix":                     "nix",
	"MacPorts":                "macports",
	"Fink":                    "fink",
	"Guix":                    "guix",
	"Termux":                  "termux",
	"Mac App Store":           "mac-app-store",
	"Conda":                   "conda",
	"MSYS2":                   "msys2",
	"Cygwin":                  "cygwin",
	"Scoop":                   "scoop",
	"Chocolatey":              "chocolatey",
	"WinGet":                  "winget",
	"WindowsApps":             "windowsapps",
	"Node.js package manager": "node-package-manager",
	"Cargo":                   "cargo",
	"pipx":                    "pipx",
	"uv":                      "uv",
	"asdf":                    "asdf",
	"mise":                    "mise",
	"SDKMAN!":                 "sdkman",
	"dpkg":                    "dpkg",
	"RPM":                     "rpm",
	"pacman":                  "pacman",
	"apk":                     "apk",
	"XBPS":                    "xbps",
}

func managerInfoFor(name string) ManagerInfo {
	name = strings.TrimSpace(name)
	if name == "" {
		return ManagerInfo{}
	}
	if id, ok := canonicalManagerIDs[name]; ok {
		return ManagerInfo{ID: id, Name: name}
	}
	return ManagerInfo{ID: name, Name: name}
}

// Gate writes before lock acquisition: even transaction recovery can change the target.
func (e *Engine) authorize(ctx context.Context, mutation bool) error {
	_, err := e.selectRoute(ctx, mutation)
	return err
}

func (e *Engine) detectOwnershipInfo(ctx context.Context) (ManagerInfo, error) {
	i := e.cfg.Install
	target, err := e.cfg.ResolveInstallPath(e.platform)
	if err != nil && (i.Type == "file" || i.Type == "directory") {
		return ManagerInfo{}, wrap("config", err)
	}
	var owner string
	if e.DetectManager != nil {
		owner, err = e.DetectManager(ctx, target)
		if ctx.Err() != nil {
			return ManagerInfo{}, wrap("cancelled", ctx.Err())
		}
		if err != nil {
			return ManagerInfo{}, wrap("manager_detection", err)
		}
		owner = strings.TrimSpace(owner)
	}
	if owner == "" && target != "" {
		owner, err = detectOwner(ctx, e.platform.OS, target)
		if ctx.Err() != nil {
			return ManagerInfo{}, wrap("cancelled", ctx.Err())
		}
		if err != nil {
			return ManagerInfo{}, wrap("manager_detection", err)
		}
	}
	return managerInfoFor(owner), nil
}

func detectOwner(ctx context.Context, osName, target string) (string, error) {
	paths := []string{target}
	if osName == runtime.GOOS {
		if real, err := filepath.EvalSymlinks(target); err == nil && real != target {
			paths = append(paths, real)
		}
	}
	for _, p := range paths {
		if name := managerForPath(osName, p); name != "" {
			return name, nil
		}
	}
	if osName != runtime.GOOS {
		return "", nil
	}
	for _, p := range paths {
		for dir := p; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if osName == "darwin" && strings.HasSuffix(dir, ".app") {
				if fi, err := os.Stat(filepath.Join(dir, "Contents", "_MASReceipt", "receipt")); err == nil && fi.Mode().IsRegular() {
					return "Mac App Store", nil
				}
			}
			if fi, err := os.Stat(filepath.Join(dir, "conda-meta", "history")); err == nil && fi.Mode().IsRegular() {
				return "Conda", nil
			}
		}
	}
	if osName == "linux" {
		return linuxOwner(ctx, paths, queryOwnership)
	}
	return "", nil
}

// Only recognize distinctive package layouts, not shared prefixes like /usr/bin.
func managerForPath(osName, path string) string {
	p := filepath.ToSlash(filepath.Clean(path)) + "/"
	switch osName {
	case "darwin", "linux":
		if strings.Contains(p, "/Cellar/") || strings.Contains(p, "/Caskroom/") {
			return "Homebrew"
		}
		if strings.HasPrefix(p, "/nix/store/") {
			return "Nix"
		}
		if osName == "darwin" {
			switch {
			case strings.HasPrefix(p, "/opt/local/"):
				return "MacPorts"
			case strings.HasPrefix(p, "/opt/sw/"), strings.HasPrefix(p, "/sw/"):
				return "Fink"
			}
		}
		if osName == "linux" {
			switch {
			case strings.HasPrefix(p, "/snap/"), strings.HasPrefix(p, "/var/lib/snapd/snap/"):
				return "Snap"
			case strings.HasPrefix(p, "/var/lib/flatpak/app/"), strings.Contains(p, "/.local/share/flatpak/app/"):
				return "Flatpak"
			case strings.HasPrefix(p, "/gnu/store/"):
				return "Guix"
			case strings.HasPrefix(p, "/home/linuxbrew/.linuxbrew/"):
				return "Homebrew"
			case strings.HasPrefix(p, "/data/data/com.termux/files/usr/"):
				return "Termux"
			}
		}
	case "windows":
		p = strings.ToLower(strings.ReplaceAll(p, `\`, "/"))
		switch {
		case strings.Contains(p, "/msys64/"), strings.Contains(p, "/msys32/"):
			return "MSYS2"
		case strings.Contains(p, "/cygwin64/"), strings.Contains(p, "/cygwin/"):
			return "Cygwin"
		case strings.Contains(p, "/scoop/apps/"):
			return "Scoop"
		case strings.Contains(p, "/chocolatey/lib/"):
			return "Chocolatey"
		case strings.Contains(p, "/winget/packages/"):
			return "WinGet"
		case strings.Contains(p, "/program files/windowsapps/"):
			return "WindowsApps"
		}
	}
	switch {
	case strings.Contains(p, "/node_modules/"):
		return "Node.js package manager"
	case strings.Contains(p, "/.cargo/bin/"):
		return "Cargo"
	case strings.Contains(p, "/pipx/venvs/"):
		return "pipx"
	case strings.Contains(p, "/uv/tools/"):
		return "uv"
	case strings.Contains(p, "/.asdf/installs/"):
		return "asdf"
	case strings.Contains(p, "/mise/installs/"):
		return "mise"
	case strings.Contains(p, "/.sdkman/candidates/"):
		return "SDKMAN!"
	}
	return ""
}
