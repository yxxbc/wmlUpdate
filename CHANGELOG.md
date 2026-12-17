# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses
[Semantic Versioning](https://semver.org/).

## [Unreleased]

## [1.4.0] - 2026-12-17

### Fixed

- Release idle HTTP connections on SDK close, avoid overflow in large range
  downloads and reduce scratch allocations for delta application.
- Check available space before known-size writes. Preserve the installation
  journal when recovery cannot safely identify the live or backup files.

- Avoid rewriting identical HTTP metadata, bound cache directory scans and
  reuse a small extraction buffer across archive entries. Honor cancellation
  while staging and preserving files. Reject mismatched entry sizes and
  symlinked extraction destinations.

- Give Linux package ownership probes up to 15 seconds in total on cold
  package databases, without overriding a shorter caller deadline.
- Coalesce fragmented writes with a 64 KiB block per download worker. Preserve
  complete partial downloads on cancellation or rename failure and stop hashing
  on cancellation. Reject wrong-size cache entries before hashing.

### Added

- Standalone website at the domain root and a task-oriented user manual
  separate from repository engineering notes.

- Redesigned documentation with tabbed examples, Chinese onboarding and a
  searchable package manager matrix in English and Chinese.

- Opt-in package ownership policies and a Go manager detector to prevent
  built-in upgrades from overwriting package-managed installations (#20).

## [1.3.0] - 2026-12-16

### Added

- Portable installation handoff for switching updater backends: Go
  `Updater.ExportHandoff`, CLI `handoff`, a versioned JSON schema and a standalone
  Python receiver. Export rejects unfinished installs and version conflicts.

- Optional GitHub `source.prerelease_filter` (Go: `SourceConfig.PrereleaseFilter`)
  selects exact prerelease identifiers, optionally excluding final releases.
  Omit it to keep existing GitHub behavior.
- Integration cookbook and host-focused examples: a Go host lifecycle pattern
  with scheduling, consent, event bridging and deferred apply, plus a Python
  loopback HTTP/SSE client and an examples index.

### Changed

- Versioned documentation now deploys to https://wml.yxxbc.bid/ via Cloudflare Pages.
- Release and nightly workflows fail closed when signing configuration is
  missing, verify signatures before publication, check published assets
  and a clean consumer build after publication, reject
  nightly tags from the stable Release workflow, and deploy docs only after a
  verified release. Prerelease tags publish prereleases and docs without moving
  `latest`.

### Fixed

- Static feeds and `publish` now reject prerelease versions on `stable`,
  including direct checks and ordered chains. Move preview builds to a
  separate channel before upgrading. Configuration and publish specs trim
  channel whitespace so padded stable names cannot enable prereleases.

- File and directory recovery no longer records the new version when a second
  interruption occurs after restoring the old installation and cleaning up the
  stage but before clearing the journal.

- Corrected the documented Go minimum to 1.26, matching `go.mod`, and updated
  the architecture, testing and release-signing documentation.

## [1.2.0] - 2026-12-07

### Added

- Opt-in concurrent `newest` discovery across release sources, selecting the
  highest platform-eligible version without reporting an incomplete check as
  up to date. Existing ordered `chain` behavior is unchanged.

- Optional signed artifact deltas for static feeds, with a build command and
  full-download fallback when the exact base is missing or the delta cannot be used.

### Changed

- Overlapping local API checks with the same explicit `current_version` share
  one discovery flight (the SDK already allows this with
  `Options.CoalesceChecks`). A burst no longer multiplies source traffic or
  GitHub rate-limit usage; completed checks are not cached.
- Signed static feeds fetch the manifest and its detached signature in
  parallel, saving one round trip per check.
- The metadata cache (256 responses, 64 MiB) and download cache (newest four
  artifacts plus the last 24 hours, partial files for seven days) are now
  bounded on disk. Pruning is best-effort and never fails an update.
- Metadata discovery is bounded to 30 seconds per GitHub fetch or static
  manifest attempt. A stalled or trickling endpoint can no longer pin a check
  for the download client's much longer timeout; ordered `chain` and
  `manifest_urls` fallback still try the next source or mirror.
- Archive extraction, archive creation, checksum verification, `fetch` output
  copies, publish copies, preserved-file copies and delta base hashing use a
  shared pooled 512 KiB copy buffer, cutting allocations and syscalls for
  archives with many entries and for multi-gigabyte artifacts.
- Unverified downloads reuse the digest computed after download instead of
  hashing the whole artifact a second time.
- Large artifacts download through a bounded number of parallel Range requests
  (default 4, 4 MiB threshold) after a capability probe; unsupported servers,
  size changes and corrupt chunks fall back to the sequential resumable path.
- A per-attempt stall watchdog turns hung metadata or artifact connections into
  retryable errors instead of waiting for the overall client timeout.
- Metadata cache reads and writes no longer hold the cache mutex during disk
  I/O, so concurrent `newest` discovery of independent sources does not
  serialize on the filesystem.
- Metadata GETs retry an interrupted response body instead of failing the
  source immediately.
- Reuse same-version, same-hash mirror snapshots before discovering mirrors again.
  Verified downloads retain safe-to-resume partial bytes across mirror failures
  and SDK restarts. Unusable range responses or stale partials trigger one clean
  retry before the artifact is verified and published.
- Add optional SDK coalescing for concurrent checks and bound the hot metadata cache.

## [1.1.0] - 2026-10-28

### Added

- macOS `.app` signer continuity: a staged app must verify and match the
  installed Developer ID team unless `allow_signer_change` is set.
- Windows retry on transient file-sharing/lock violations during install swaps.
- Relaunch retries after an update.
- A frequent-release operations guide and developer agent documentation.
- A scheduled/manual nightly prerelease workflow that never moves `latest`.
- pkg.go.dev badges and online API-reference links.
- Documentation link fixes for mike versioned URLs.

## [1.0.0] - 2026-10-28

### Added

- Ordered multi-source failover (`source.type: chain`), static manifest mirrors,
  asset mirror templates and same-version/SHA-256 download fallback.
- Explicit HTTP/HTTPS/SOCKS proxy configuration for all network requests.
- Optional macOS quarantine removal and ad-hoc app signing for directory
  installs.
- A local SDK playground and public testing guide.

## [0.1.0] - 2026-10-28

### Added

- Go library at the module root with a minimal `Check` and `Apply` API, opaque
  checked snapshots and optional progress events.
- Windows, macOS and Linux updater binary (amd64/arm64) as an optional sidecar
  and release tool.
- GitHub Releases and signed self-hosted static manifest sources.
- Language-agnostic NDJSON CLI protocol and loopback HTTP API with jobs and SSE.
- SHA-256 enforcement, optional Ed25519 detached signatures, HTTPS enforcement
  and host allowlists.
- Transactional directory/file installation, backups, rollback, crash recovery
  and a deferred helper for running Windows applications.
- Safe zip/tar extraction with traversal, symlink, hardlink and expansion
  defenses.
- Resumable downloads with retries and cache-aware source metadata.
- Self-hosting tooling: `keygen`, `publish`, `sign` and `verify`.
- Diagnostics (`doctor`, `status`), examples and production documentation.
- Apache-2.0 licensing, project branding and a release CLI.

[1.3.0]: https://github.com/yxxbc/wmlUpdate/releases/tag/v1.3.0
[1.2.0]: https://github.com/yxxbc/wmlUpdate/releases/tag/v1.2.0
[1.1.0]: https://github.com/yxxbc/wmlUpdate/releases/tag/v1.1.0
[1.0.0]: https://github.com/yxxbc/wmlUpdate/releases/tag/v1.0.0
[0.1.0]: https://github.com/yxxbc/wmlUpdate/releases/tag/v0.1.0
