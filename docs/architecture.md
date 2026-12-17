# Architecture

## Goals

1. A small Go library that embeds in an existing application without taking
   over its architecture.
2. One codebase covering Windows, macOS and Linux.
3. A stable contract for non-Go languages through optional adapters.
4. Authenticated metadata and verified artifacts.
5. Safe, recoverable installation.
6. Useful diagnostics, not silent failure.

## Non-goals

- A framework or application runtime. The SDK exposes Check and Apply; the host
  owns UI, lifecycle and restart.
- A required daemon or service. The CLI/HTTP adapters are optional.
- Mandatory delta distribution. The full artifact remains the default and the
  fallback; optional signed deltas for static feeds are an opt-in optimization.
- A system-wide scheduler. The host application decides when to check.
- A built-in package-manager update engine. The `command` strategy can invoke an
  installer, and optional external adapters (WUAP v1) can route scoped updates to
  the native manager, but rollback and native policy remain owned by that manager.
- Code signing. The updater preserves bytes; macOS notarization and Windows
  Authenticode signing remain part of your release pipeline.
- A hosted update service. Any static web server is sufficient.

## Backend handoff

The [handoff](migration.md) exports identity, not private state. Under the
app lock it checks the journal, outstanding helper plans and host-confirmed
version without recovery or discovery. The host must serialize the broader
cutover: the snapshot is neither a lease nor an instruction to install.

## Component map

```text
github.com/yxxbc/wmlUpdate (package wmlupdate)
  └─ public SDK: New, Check, Apply, Options, Config, Event
       └─ internal/engine ──────── orchestration, checked snapshots, results
            ├─ internal/source ──┬─ github.go   Releases API + checksums
            │                    ├─ static.go   signed manifest + mirrors
            │                    ├─ chain.go    ordered failover
            │                    ├─ mirrors.go  health-scored adaptive pool
            │                    └─ newest.go   bounded concurrent discovery
            ├─ internal/httpx ──── hardened client, retry, resumable download
            ├─ internal/manifest  manifest model, validation, signature
            ├─ internal/delta ──── delta patch application
            ├─ internal/deltaindex signed delta index
            ├─ internal/checksum  SHA-256 and sha256sum parsing
            ├─ internal/install ─┬─ Prepare    staging / extract / preserve
            │                    └─ Apply      journal, backup, swap, rollback
            ├─ internal/archive   safe zip/tar extraction and creation
            ├─ internal/adapter   external package-manager adapter protocol (WUAP v1)
            ├─ internal/state     atomic JSON state and install journal
            ├─ internal/lock      per-app advisory lock
            └─ internal/sign      Ed25519 keys and detached signatures

cmd/wml-update
  └─ internal/cli ──────────────── commands, release tooling, sidecar adapter
       ├─ internal/engine ──────── same engine as the SDK
       └─ internal/api ─────────── optional loopback HTTP API, jobs, SSE

internal/publish ───────────────── release archive/manifest/checksum tooling
```

The **SDK is the primary product**. `cmd/wml-update` is optional: it packages
releases (`publish`, `keygen`, `sign`, `verify`) and exposes the same engine to
non-Go languages through NDJSON and HTTP. It does not participate in a Go
application's runtime unless the application chooses the sidecar mode.

Supporting packages: `internal/version` (strict SemVer), `internal/platform`
(normalization and asset heuristics), `internal/event` (event contract),
`internal/config` (strict JSON loading, programmatic preparation, validation),
`internal/adapter` (external package-manager adapter protocol and transport),
`internal/buildinfo` (ldflags).

## External package-manager adapters

When `manager_adapters` is configured, ownership routing (`managed`/`auto`) can
select an external adapter instead of the native WML download/install path.
`Check` remains read-only (`discover` + `plan`), `Apply` sends the exact checked
plan to the adapter under the application lock, and failures stay on the adapter
route with no fallback to WML overwrite installation. Without adapter
configuration the original ownership and update paths are unchanged. The
protocol, plan scope rules, error codes and security limits are documented in
the [package manager adapter guide](adapters.md) and
[ADR 0008](https://github.com/yxxbc/wmlUpdate/blob/main/docs/adr/0008-package-manager-adapter-protocol.md).

## Public SDK surface

```go
type Options struct {
    ConfigPath, BaseDir, CurrentVersion string
    Config   *Config
    Platform *Platform
    Events   EventFunc
}

func New(Options) (*Updater, error)
func (*Updater) Check(context.Context) (*Update, error)
func (*Updater) Apply(context.Context, *Update, ApplyOptions) (*Result, error)
func (*Updater) Close()
```

`Update` is an opaque checked snapshot: public fields are informational, while
the exact release and selected asset are retained privately. `Apply` validates
and uses that snapshot, so a source change between Check and Apply cannot swap
the artifact silently. `Update` values are not serializable.

## Update flow

```text
Check / Apply
   │
   ├─ load strict config, resolve target platform
   ├─ determine current version (explicit > state > config)
   ├─ Check: fetch metadata, select asset, compare versions (read-only)
   ├─ Apply: acquire per-app lock
   ├─ recover interrupted transaction (if any)
   ├─ use the exact checked release snapshot (no metadata re-fetch)
   ├─ download to state/downloads with Range resume and retry; when signed
   │  deltas are enabled and the exact cached base exists, try a verified delta
   │  first and fall back to the full artifact
   ├─ verify size + SHA-256 (and authenticated hash source)
   ├─ install strategy:
   │    ├─ directory: extract → preserve → journal → swap → backup
   │    ├─ file:      stage → journal → backup → rename
   │    ├─ command:   run verified installer
   │    └─ external:  return artifact path
   └─ record state, optional relaunch, emit result
```

## Trust model

The source URL and configuration are trusted; everything fetched over the
network is untrusted.

1. **Metadata authenticity**
   - Self-hosted manifests are signed with Ed25519 when a public key is
     configured. The signature covers the exact raw bytes, so whitespace and
     key ordering are not ambiguous.
   - GitHub metadata is authenticated by TLS and the GitHub API. Hash strength
     is improved by requiring the API's asset `digest` or a `checksums.txt`
     asset. An optional signed checksums file provides an independent trust
     anchor.
2. **Artifact integrity**
   - Every download requires a SHA-256. Downloading is refused otherwise unless
     the dangerous `allow_unverified_assets` flag is set.
   - The hash is taken from a signed manifest, a signed checksums file, or
     GitHub's API digest.
3. **Network boundaries**
   - HTTPS is required except loopback or explicit opt-in.
   - Redirects are re-evaluated against scheme, host allowlist and count.
   - Authorization headers are not forwarded to a different host by Go's
     redirect policy; self-hosted headers are only attached to same-host
     assets at the model layer.
4. **Filesystem safety**
   - Archive extraction rejects absolute paths, Windows volume paths, `..`
     traversal, escaping symlinks, hardlinks, device/FIFO entries, duplicate
     symlink-parent writes, excessive entries and excessive expansion.
   - Install targets are validated against filesystem root, the home directory,
     symlink targets and state-directory overlap.
   - Staging and backups are siblings of the target, keeping renames on one
     filesystem.
5. **Local API**
   - Bearer token required, constant-time comparison.
   - Loopback bind by default; remote binding requires an explicit flag.
   - No CORS policy is added, so browser origins cannot call it cross-site
     without the token.

## Installation transaction

State is kept in `<state_dir>/state.json`. Before any live rename, a pending
journal records target, stage, backup, versions and phase.

### Directory / file replace

1. `prepared`: artifact verified, new tree staged; live target untouched.
2. Rename target → backup (`backed_up` saved).
3. Rename stage → target (`committed` saved).
4. Append backup metadata, write installed version, clear journal.
5. Prune backups beyond `keep_backups`.

On failure, the backup is restored. On the next mutating command, recovery
inspects the journal:

- `prepared` with backup present and target missing: restore backup.
- `backed_up` with both target and backup present and stage gone: finalize the swap.
- `backed_up` with target present but backup and stage gone: recovery may have
  already restored the old target. Keep the recorded version and clear the journal.
- A committed swap requires a live target and no stage. If the target is
  missing, record restore intent before moving the backup back. If neither
  copy exists, retain the journal and report an error.
- Reject aliased paths and unexpected file types before cleanup. After swap
  renames, parent directory sync is best effort, not a power-loss guarantee.
- Command installers are not recoverable; the journal is cleared with a warning
  telling the operator to verify the application manually.

Backups are retained as siblings of the target so rollback requires only
renames. `rollback` moves the current installation aside and restores the latest
backup.

### Why a detached helper

On Windows, a running executable and loaded DLLs cannot be replaced, and the
updater itself may live inside the application directory. With `--defer`:

1. The parent updater downloads, verifies, extracts and writes a plan.
2. It copies its own executable into the state directory.
3. It starts the copied helper detached with `--wait-pid` values, then exits.
4. The helper waits for the application to exit, acquires the lock, runs the
   same journaled apply path, optionally relaunches, and writes a result file.

This avoids depending on a helper inside the tree being replaced.

## State and concurrency

- One advisory lock per `app_id` serializes mutating operations across processes.
- API jobs reject a second mutating job; the CLI additionally uses the file lock.
- `state.json` writes are atomic (temp file, fsync, rename, directory fsync).
- Source metadata uses ETag/Last-Modified caches stored under the state directory.
- Downloads are named by expected SHA-256, so concurrent or repeated checks do
  not trust stale content.

## Result and event contract

`--json` writes one JSON object per line:

- `log`, `warning`, `progress`: progress is `download` with `bytes`, `total`,
  `percent`.
- `result`: exactly one terminal successful object.
- `error`: terminal failure with a stable code.

The same shapes are returned by the HTTP job API. See
[integration](integration.md).

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Success |
| 1 | Internal error / diagnostics failure |
| 2 | Usage or configuration error |
| 3 | Source, network, no release or no matching asset |
| 4 | Integrity / signature / checksum failure |
| 5 | Installation or rollback failure |
| 6 | Lock, state or I/O failure |
| 130 | Cancelled |

## Extension points

- New source: implement `source.Provider` and normalize to `release.Release`.
- New installer: add a strategy to config validation, `Prepare` and `Apply`,
  with a journal phase and rollback semantics.
- New API: the engine is independent of Cobra and HTTP.

## Decisions

- [ADR 0001: Go static binary](adr/0001-go-static-binary.md)
- [ADR 0002: subprocess NDJSON plus local HTTP (superseded as primary by 0005)](adr/0002-subprocess-json-and-http.md)
- [ADR 0003: transactional replace with backups](adr/0003-transactional-install.md)
- [ADR 0004: supply-chain verification](adr/0004-supply-chain-verification.md)
- [ADR 0005: SDK-first public API](adr/0005-sdk-first-public-api.md)
- [ADR 0006: ordered source chains](adr/0006-source-chains.md)
- [ADR 0007: optional signed deltas](adr/0007-optional-signed-deltas.md)
