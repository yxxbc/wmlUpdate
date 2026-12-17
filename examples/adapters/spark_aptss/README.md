# Spark Store / APTSS reference adapter (WUAP v1)

This directory contains a reference implementation of
`wml-update-adapter/v1` for Spark Store 5.3.9's current APTSS update path.
It is an example adapter, not a bundled runtime dependency of WML Update.

It was validated against a real Linux Mint 27 host with Spark Store `5.3.9`
installed and `apm` absent (see the live-test record below). APM support is not
implemented and no claims are made for it.

## What it uses

The adapter uses only interfaces verified in the Phase 4 source/live research
(see [`docs/adapters/spark-research.md`](../../../docs/adapters/spark-research.md)):

1. Discovery (read-only):
   `/usr/bin/apt -c /opt/durapps/spark-store/bin/apt-fast-conf/aptss-apt.conf
   list --upgradable -o Dir::Etc::sourcelist=.../sources.list.d/aptss.list
   -o Dir::Etc::sourceparts=/dev/null -o APT::Get::List-Cleanup=0`
2. Plan (read-only):
   `/usr/bin/apt download <pkg>=<version> --print-uris ...` (must include
   `SHA512`)
3. Apply:
   download the exact `<pkg>=<version>` into a private temporary directory,
   verify size and SHA512, then run Spark's own privileged entry point:
   `/usr/bin/pkexec /opt/spark-store/extras/shell-caller.sh ssinstall <deb>
   --delete-after-install --no-create-desktop-entry`
   and verify the installed version with `dpkg-query`.

No shell interpolation is used for commands, package names must match
`^[a-z0-9][a-z0-9+.-]*$`, and an install is not started if the downloaded deb
size or SHA512 differs from the Spark index.

## Capabilities and limits

| Capability | Value | Note |
| --- | --- | --- |
| `discover`, `plan`, `apply` | true | one configured Debian package per adapter instance |
| `progress` | true | stage progress (download/verify/install 0/100), not byte-level streaming |
| `cancel` | true | signals the adapter's child process group; not an APTSS rollback |
| `scoped_update` | true | single package, `requires_privilege: true` |
| `status`, `batch`, `rollback` | false | APTSS has no rollback and no machine status API |

Limits and honest failure behavior:

- **Strict SemVer only (WUAP v1):** packages whose current/available Debian
  version cannot be represented as strict SemVer (for example epoch `:` or `~`
  versions) are rejected with `unsupported_version` instead of being silently
  normalized. `fastfetch 2.57.1+dfsg-1ubuntu1 -> 2.68.1` is representable;
  many Debian packages will not be.
- **APTSS has no rollback:** after install starts, a failure or cancellation is
  reported with `state_modified: "unknown"`. A successful update is verified
  through `dpkg-query`; `ssinstall` success markers are also checked because it
  can exit zero while printing failure markers.
- **Elevation:** the adapter invokes Spark Store's own
  `pkexec ... shell-caller.sh ssinstall` entry point. On hosts where polkit
  requires authentication or the policy differs, apply fails with
  `permission_denied` and `state_modified: "no"` before installing.
- **One package per adapter:** configure `--package <debian-name>` in
  `manager_adapters[].args`; it does not update whole systems or multiple
  packages.
- **No source refresh:** the adapter never calls `aptss ssupdate` implicitly.
- **No APM:** `apm`/amber-pm is not implemented.
- **Spark can diverge from distro packages and state:** the Spark repository may
  offer different versions from the distribution (the live test upgraded
  `fastfetch` from Ubuntu `2.57.1+dfsg-1ubuntu1` to Spark `2.68.1`), and root
  `aptss` invocations (including the root `ssinstall` path) can create symlinks
  in `/opt/durapps/spark-store/bin/apt-fast-conf/sources.list.d` mirroring
  `/etc/apt/sources.list.d`, create `/var/lib/ssinstall`, or manage its own apt
  lists. The adapter does not clean those Spark-managed paths; review Spark's
  behavior before enabling updates on a production host.

## Configure WML Update

```json
{
  "schema_version": 1,
  "app_id": "com.example.fastfetch",
  "channel": "stable",
  "current_version": "2.57.1+dfsg-1ubuntu1",
  "source": {
    "type": "static",
    "manifest_url": "https://updates.invalid.example/manifest.json"
  },
  "install": {
    "type": "file",
    "path": "/usr/bin/fastfetch",
    "update_policy": "managed",
    "manager": "spark.aptss"
  },
  "manager_adapters": [
    {
      "id": "org.wml.spark-aptss",
      "enabled": true,
      "transport": "exec",
      "command": "/usr/bin/python3",
      "args": [
        "/opt/wml/spark_aptss/adapter.py",
        "--package",
        "fastfetch"
      ],
      "timeout": "30m"
    }
  ]
}
```

The configured `manager_adapters[].id` must equal `describe.id` (default
`org.wml.spark-aptss`; pass `--id` if you need a different id). The descriptor
manager id is `spark.aptss` (or pass `--manager-id`). `install.manager` in the
configuration must match that manager id.

The adapter is stdlib-only Python 3. Copy `adapter.py` to an absolute path
(such as `/opt/wml/spark_aptss/adapter.py`) and keep it executable or invoke it
through `/usr/bin/python3` as shown.

## Tests and live validation

Local deterministic tests use fake apt/pkexec/dpkg commands:

```bash
python3 examples/adapters/spark_aptss/test_adapter.py -v
```

Live validation record (2026-12-17, Linux Mint 27, x86_64):

- Host had Spark Store `5.3.9`, `aptss`, `ssinstall`, no `apm`.
- Spark's APT config reported `fastfetch 2.57.1+dfsg-1ubuntu1 -> 2.68.1`; the
  plan contained size `7,083,552` and the index SHA512.
- Read-only WML `check` returned `update_available` with backend
  `{"type":"package_manager","id":"org.wml.spark-aptss","manager_id":"spark.aptss"}`
  and did not write `state.json`.
- Real WML `update` downloaded the deb, verified SHA512, installed through
  `pkexec /opt/spark-store/extras/shell-caller.sh ssinstall`, and verified
  `dpkg-query` reports `2.68.1` with status `install ok installed`; WML state
  recorded `strategy: package_manager`, adapter/manager/package/operation ids.
- The original `fastfetch 2.57.1+dfsg-1ubuntu1` package was downloaded from the
  Ubuntu mirror, verified by SHA256, and used to restore the host after the
  test. Temporary host files were removed.

Not live-validated: APM, cancellation, rollback (not supported), non-SemVer
packages, ACE container installation, and other Spark Store versions.
