# WML stability lab

The stability lab is a real-process verification harness for WML Update. It
builds a `wmlab`-tagged copy of the CLI, publishes signed releases to a
loopback HTTP server with injectable faults, runs actual child processes and
kills them at transaction boundaries. It is deliberately separate from the unit
test suite so a normal `go test ./...` stays fast.

```bash
go run ./cmd/wml-lab --quick
go run ./cmd/wml-lab                     # full matrix and larger soak counts
go run ./cmd/wml-lab --suite interrupt --keep
go run ./cmd/wml-lab --json --report lab-report.json
```

## Suites

| Suite | What runs | Main assertions |
| --- | --- | --- |
| `ecosystem` | Catalog validation plus Python and Node.js adapter conformance against the real CLI | Referenced paths exist; adapters parse events, surface typed errors, run HTTP jobs/SSE and rollback |
| `interrupt` | Directory and file installs, fresh installs and upgrades, killed at `prepared`, `backed_up`, `activated`, `committed` or `completed`; recovery itself killed after restoring a backup or removing a stage | Target is absent or complete with the matching version; state/journal/backups agree with disk; no staging leftovers; second recovery is idempotent |
| `network` | Transient 503/429 metadata failures, truncated download resumed with Range, download killed mid-transfer, checksum mismatch, tampered manifest signature, unreachable source, SDK snapshot after manifest/artifact swap | Failures never touch the target or commit state; retries succeed; resumed bytes verify; `Apply` installs the checked snapshot, not later source changes |
| `concurrency` | Multiple CLI `update` processes on one installation; coalesced SDK checks with and without one canceled waiter, and with the last waiter cancelling; two SDK `Apply` calls on one checked snapshot; read-only target directory | One writer wins, others observe `up_to_date`; overlapping checks issue one discovery request; canceling one waiter does not cancel the flight (canceling the last one does); only the lock winner writes and keeps one backup; permission failure preserves the old installation |
| `soak` | Repeated `Check` calls through one SDK updater, update/rollback CLI cycles, sequential updates with `keep_backups: 2` | Latency percentiles, 304 metadata cache hits, goroutine/FD/heap observations; state directory does not grow across cycles; backups stay bounded |

`--quick` shortens the interrupt matrix and soak counts for local and CI
smoke runs. It still exercises every suite.

## How interruptions are deterministic

Production binaries never contain test synchronization. The lab builds the CLI
with `-tags wmlab`; the tagged `internal/install/labhook_enabled.go` checks
`WML_LAB_SYNC` and `WML_LAB_SYNC_FILE`. When the named boundary is reached, the
child writes a marker file and blocks. The parent waits for the marker and then
`Kill()`s the process (SIGKILL on Unix, `TerminateProcess` on Windows). No sleep
is used to guess timing.

A normal build links `labhook_disabled.go` where the same call is an empty
function. The `release-build-ignores-lab-sync` scenario builds an untagged
binary and verifies that the marker is never created and the update completes.

Recovery assertions cover both phases of a crash: what remains on disk and what
`state.json` records after the next command recovers the journal. The lab also
verifies that an interrupted first install that already activated the new tree
is recognized as complete only when the transaction recorded that no target
existed beforehand.

## What the lab does not prove

- **Power loss or filesystem persistence.** Killing a process is not a power
  cut; journal and directory sync behavior under real storage failure needs a
  controlled VM.
- **Real network conditions.** The server is loopback; latency and packet loss
  models are not simulated. Soak latency numbers describe loopback and local
  disk only.
- **Code signing, notarization or Windows AV/indexer behavior.** Those require
  real signed bundles and dedicated hosts.
- **Platform coverage per run.** Each run records the current
  `GOOS/GOARCH`. Run it on each supported platform (CI runs the quick suite on
  Linux).

## Report

The CLI prints a PASS/FAIL/SKIP table and a summary. `--json` prints the full
report; `--report PATH` writes the same JSON. The report contains the schema
version, timestamp, platform, Go version, quick flag, selected suites, per-case
duration, structured details (versions, counts, percentiles, request counts) and
failure messages.

A lab failure is a bug or an unsafe gap. Keep the failure case, its details and
a minimal reproduction; fix it with a focused test before treating the change
as done.

## Adding a scenario

1. Put the scenario in the matching `internal/lab` suite and register it with
   `caseRun`. Use the workspace helpers (`PublishDirectory`, `PublishFile`,
   `WriteConfig`, `RunCLI`, `ReadState`) so every scenario uses signed feeds and
   isolated paths.
2. Assert observable behavior on disk and in state, not just exit codes.
3. For a new interruption point, add a `labPoint("name")` call in
   `internal/install/install.go` and a row in the interrupt matrix.
4. Run `go vet ./...`, `go test ./... -count=1`, `go test -race ./... -count=1`
   and `go run ./cmd/wml-lab --quick`.
