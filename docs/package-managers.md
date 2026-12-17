# Package manager compatibility

**Since v1.4.0.** Choose who updates each installation.
WML Update can step aside for **any** package manager, including a private one.
By itself it does not install packages, run upgrade commands or request
elevation; when an optional [package-manager adapter](adapters.md) is enabled and
matches the detected owner, WML hands the scoped update to that adapter instead
of overwriting files.

[Find a manager](#how-to-read-the-tables) · [Linux](#linux) · [macOS](#macos) · [Windows](#windows) · [Developer tools](#developer-tools) · [Custom managers](#custom-managers)

## Choose a policy

| Distribution | `install.update_policy` | Result |
| --- | --- | --- |
| Standalone download | `self` (default) | Existing update behavior |
| Packaged build with a known owner | `managed` | Check and explicit fetch only |
| One build for multiple channels | `auto` | Block mutations on detection; otherwise allow |
| No updater traffic | `disabled` | Block checks, fetch and mutations |

For a packaged build, ship this fragment in the **local** configuration:

```json
{
  "install": {
    "type": "file",
    "path": "/usr/bin/myapp",
    "update_policy": "managed",
    "manager": "APT"
  }
}
```

The manager is a display name or a stable manager ID, **not a command**. With a
known owner, prefer `managed` over guessing. In particular, a directory may
contain packaged files even when the directory itself has no registered owner.

If `manager_adapters` is configured and an enabled adapter matches that owner,
`managed` and `auto` route checks and updates to the adapter (with no fallback to
WML overwrite installation). Without a matching adapter, the behavior in the
tables below is unchanged. See [package manager adapters](adapters.md).

## How to read the tables

- **Query**: check a local package database for the specific target.
- **Layout**: match a path or local marker, not verified provenance.
- **Explicit**: ship `managed` or provide a Go detector. No automatic claim.

Auto checks the configured target and, on the native OS, its resolved symlink
destination when available. An unknown path, missing tool or unrecognized layout
can allow self-update. A matching layout can also block a standalone install.
Checks do not identify the manager; ownership is evaluated before applying.

## Linux

| Manager or family | Detection | Signal |
| --- | --- | --- |
| APT, aptitude, dpkg, nala | Query | `/usr/bin/dpkg-query -S` → dpkg |
| DNF, YUM, Zypper, RPM, rpm-ostree packages registered with RPM | Query | `/usr/bin/rpm -qf` → RPM |
| pacman, yay, paru, Pamac (ALPM packages) | Query | `/usr/bin/pacman -Qo` → pacman |
| Alpine apk | Query | `/sbin/apk info --who-owns` |
| Void XBPS | Query | `/usr/bin/xbps-query -o` |
| Snap | Layout | `/snap/`, `/var/lib/snapd/snap/` |
| Flatpak | Layout | `/var/lib/flatpak/app/`, `…/.local/share/flatpak/app/` |
| Nix, Guix | Layout | `/nix/store/`, `/gnu/store/` |
| Homebrew / Linuxbrew | Layout | Cellar, Caskroom or `/home/linuxbrew/.linuxbrew/` |
| Termux | Layout | `/data/data/com.termux/files/usr/` |
| Portage, Paludis, Slackware pkgtools, opkg, Entware, Solus eopkg, Clear Linux swupd, AppImage managers, custom OSTree deployments | Explicit | No dedicated probe |

Only native Linux auto detection starts these read-only queries, in table order,
after local hints. No shell, user PATH lookup or remote index is used. The
combined query budget is 15 seconds (or an earlier caller deadline). Exit 0 with output indicates ownership;
missing tools, exit 1 or empty successful output count as no match. Other
execution errors and timeouts block the operation. Paths containing glob
characters are skipped. Sandboxed paths such as Flatpak's `/app` need explicit
policy. Frontends are reported as their underlying database, not guessed.

Query references: [dpkg-query](https://manpages.debian.org/unstable/dpkg/dpkg-query.1.en.html),
[pacman](https://man.archlinux.org/man/pacman.8),
[Void handbook](https://docs.voidlinux.org/xbps/),
[Arch package manager comparison](https://wiki.archlinux.org/title/Pacman/Rosetta).

## macOS

| Manager | Detection | Signal |
| --- | --- | --- |
| Homebrew formulas and casks | Layout | `/Cellar/` or `/Caskroom/` path segment |
| MacPorts | Layout | `/opt/local/` |
| Fink | Layout | `/opt/sw/` or `/sw/` |
| Nix | Layout | `/nix/store/` |
| Mac App Store / mas | Layout | Regular file at `Contents/_MASReceipt/receipt` inside an app bundle |
| Installer PKG, Munki, Jamf, Kandji, MacUpdater, copied Homebrew casks | Explicit | An app under `/Applications` alone is ambiguous |

## Windows

| Manager | Detection | Signal (case insensitive) |
| --- | --- | --- |
| WinGet portable packages | Layout | `/WinGet/Packages/` |
| Microsoft Store / MSIX | Layout | `/Program Files/WindowsApps/` |
| Scoop | Layout | `/scoop/apps/` |
| Chocolatey | Layout | `/chocolatey/lib/` |
| MSYS2 | Layout | `/msys64/` or `/msys32/` |
| Cygwin | Layout | `/cygwin64/` or `/cygwin/` |
| MSI, EXE installers, Ninite, Intune, Configuration Manager, PDQ Deploy, UniGetUI | Explicit | Use the underlying package layout if available, otherwise declare the owner |

WinGet and Chocolatey can launch installers outside their own directories.
A generic `Program Files` path is not evidence of ownership.

## Developer tools

| Ecosystem | Detection | Signal |
| --- | --- | --- |
| Conda, Mamba, Micromamba | Layout | Ancestor with `conda-meta/history` |
| npm, pnpm, Yarn, Bun | Layout | `node_modules` segment, reported as Node.js package manager |
| Cargo | Layout | `.cargo/bin` |
| pipx, uv | Layout | `pipx/venvs`, `uv/tools` |
| asdf, mise, SDKMAN! | Layout | `.asdf/installs`, `mise/installs`, `.sdkman/candidates` |
| pip, Poetry, PDM, Go install, RubyGems, Bundler, Composer, NuGet, dotnet tools, vcpkg, Conan, Spack, pkgsrc, FreeBSD pkg | Explicit | Shared prefixes or custom environments |

These rules identify common layouts, not every package installed by a tool.
A bundled dependency inside an app is not a reason to block the parent app.

## Custom managers

Use `managed` with any name in JSON, or supply a function in Go with
`install.update_policy` set to `auto`:

```go
opts.DetectManager = func(ctx context.Context, target string) (string, error) {
    owned, err := companyRegistry.Owns(ctx, target) // provided by the host
    if err != nil { return "", err }
    if owned { return "Company Store", nil }
    return "", nil // continue built-in detection
}
```

The callback runs first. Return an error to stop rather than guess.
A pathless external or command install may pass an empty target.

## Handling a blocked update

- `package_managed`: show the owner and direct users to that manager. In Go,
  use `errors.As` with `*wmlupdate.ManagedError` to read `Manager`.
- `manager_detection`: ownership lookup failed. Resolve the error before retrying.
- `updates_disabled`: hide update actions.

These gates cover immediate and deferred apply, forced update, rollback and
mark-installed. They do not revoke helpers already scheduled. Explicit fetch
only downloads an artifact; it does not transfer installation ownership.
See [configuration](configuration.md#install) and the [Go SDK](sdk.md).
