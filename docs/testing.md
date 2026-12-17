# Testing

You do not need to create an external package to test WML Update. The repository
contains unit, integration and end-to-end tests for the engine and the public
SDK.

## Automated test suite

```bash
git clone https://github.com/yxxbc/wmlUpdate.git
cd wmlUpdate
make test
```

This runs:

- strict SemVer, config, manifest and signing tests
- archive traversal, symlink, hardlink and expansion defenses
- source discovery for GitHub Releases, static mirrors, ordered chains,
  health-scored mirror migration/cooldown and download failover
- resumable downloads, checksums and HTTP policy
- transactional directory/file installs, backups, recovery and rollback
- the public SDK and local HTTP API
- an external-consumer compile check is not part of the suite, but the SDK tests
  exercise the public API directly

Race detector:

```bash
make race
```

CI runs the suite on Ubuntu, macOS and Windows, plus `go vet`, `govulncheck`,
cross-compilation, the SDK playground, `mkdocs build --strict`, `actionlint` and
`goreleaser check`. The same playground can be run on every platform with
`make e2e`.

## One-command local end-to-end test

```bash
make e2e
# or
go run ./examples/playground
```

The playground:

1. creates a temporary v1 application tree;
2. builds a v2 zip;
3. computes its SHA-256 and writes a loopback manifest;
4. serves it through an in-process HTTP server;
5. calls the public SDK with `Check`, then `Apply`;
6. verifies the installed file and the post-update `Check`;
7. prints `local SDK end-to-end test passed`.

Use `-keep` to inspect the generated source, target, state, backup and logs:

```bash
go run ./examples/playground -keep
```

The playground uses an **unsigned** loopback manifest to keep the harness small.
Ed25519 manifest and checksum signatures are covered by the automated tests and
are expected in production.

## Package-manager adapter conformance

When `manager_adapters` is enabled, the engine conformance suite drives both the
Go and Python mock adapters through real checked-plan and apply flows:

```bash
go test ./internal/engine -run 'TestAdapterConformanceMocks' -v
go test ./internal/engine -run 'TestAdapterIntegration|TestAdapterPythonMock' -v
```

It covers success, up-to-date, permission/dependency errors, protocol garbage,
oversized lines, duplicate terminals, unknown request IDs, expired and consumed
plans, scope violations, cancellation, timeouts, crashes and concurrent checks.
The Python implementation is skipped when no interpreter is available. See the
[package manager adapter guide](adapters.md) for the protocol and mock contracts.

## Stability lab

The unit and end-to-end suites above do not kill real processes or inject
network faults. The separate stability lab does:

```bash
go run ./cmd/wml-lab --quick
go run ./cmd/wml-lab --suite interrupt --keep
```

It builds a `wmlab`-tagged CLI, serves signed releases over loopback HTTP with
injectable failures, kills child processes at transaction boundaries, runs
concurrent CLI/SDK operations and soak cycles, and writes a structured report.
See the [stability lab guide](stability-lab.md) for the matrix and limits.

## Test your own configuration

For a real config, use the CLI diagnostics first:

```bash
wml-update --config updater.json doctor --current-version 1.4.2
wml-update --config updater.json --json check --current-version 1.4.2
wml-update --config updater.json update --dry-run --current-version 1.4.2
wml-update --config updater.json fetch --output /tmp/app.zip --current-version 1.4.2
```

`fetch` performs discovery, download and SHA-256 verification without touching
the install tree. Inspect the artifact, then run `update` when ready.

To test a different platform without leaving your machine, use `--os` and
`--arch`; install paths and asset rules are resolved for that target.

## Test a self-hosted release locally

```bash
wml-update keygen --out-dir keys
wml-update publish --spec publish.json --out public/stable --key keys/signing-key.pem
python3 -m http.server 18080 --directory public
```

Then point a temporary config at:

```text
http://127.0.0.1:18080/stable/manifest.json
```

and run `check` or `update`. Loopback HTTP is allowed by the default security
policy. Use a temporary `state_dir` and install target for the test.

## Test a GitHub release

Create a scratch repository or a prerelease in an existing one, attach the
platform archives and `checksums.txt`, then:

```bash
wml-update --config test-updater.json check --current-version 0.0.1
wml-update --config test-updater.json fetch --output /tmp/artifact
```

For private repositories, set the token environment variable named by
`source.token_env`. Do not put the token in the JSON file.

## Test Windows deferred apply

On Windows, with the target process running:

```bash
wml-update --config updater.json update --defer --wait-pid <pid> --json
```

The parent returns `apply_scheduled`; the application should exit. The helper
writes its outcome to:

```text
<state_dir>/plans/<plan_id>.json.result
```

The same behavior is available from the SDK with `ApplyOptions{Defer: true,
WaitPIDs: ...}`.

## Test the release CLI

```bash
wml-update keygen --out-dir /tmp/test-keys
wml-update publish --spec publish.json --out /tmp/test-public --key /tmp/test-keys/signing-key.pem
wml-update verify --manifest \
  --public-key-file /tmp/test-keys/signing-key.pub.pem \
  /tmp/test-public/manifest.json
```

This exercises archive creation, hashing, manifest validation and detached
signature verification without a network service.

## Test the SDK from another module

If you are testing your own integration, a small external module is the most
realistic check:

```bash
mkdir sdk-consumer && cd sdk-consumer
go mod init example.com/sdk-consumer
go get github.com/yxxbc/wmlUpdate@v1.4.0
```

```go
package main

import (
    "context"
    "fmt"

    wmlupdate "github.com/yxxbc/wmlUpdate"
)

func main() {
    u, err := wmlupdate.New(wmlupdate.Options{
        ConfigPath:     "updater.json",
        CurrentVersion: "1.4.2",
    })
    if err != nil { panic(err) }
    defer u.Close()

    update, err := u.Check(context.Background())
    if err != nil { panic(err) }
    fmt.Println(update.Available, update.Version)
}
```

The included `examples/go` is this pattern in runnable form.

## SDK performance baseline

```bash
go test . -run '^$' -bench '^BenchmarkSDK$' -benchmem -count=5
```

`NewClose` measures construction and shutdown with an in-memory configuration.
`CheckUpToDate` reuses one updater against a loopback server returning the full
manifest (HTTP 200), with no artifact download. Compare runs on the same host
and Go toolchain; these timings do not model public network latency.

## Download memory and file I/O

The fragment benchmark uses a 100 MiB generated zero stream in 4 KiB reads.
It includes file writes, sync and SHA-256 readback, not network latency or a
second in-memory payload. Use a fresh process per sample for peak RSS:

```sh
go test -c -o /tmp/wml-httpx.test ./internal/httpx
for workers in 1 8; do
  for run in 1 2 3 4 5; do
    /usr/bin/time -l /tmp/wml-httpx.test -test.run '^$' \
      -test.bench "DownloadFragments/workers$workers" -test.benchtime=1x
  done
done
```

The command uses macOS time (RSS in bytes); on Linux use GNU time with
`-v` (RSS in KiB). Compare medians on the same filesystem. B/op is cumulative
Go allocation, not peak resident memory. Write calls are not device writes:
the OS may cache, coalesce or defer I/O.

## Repeated checks, archive extraction and cache maintenance

Run these cases separately so their peak RSS values do not overlap. As above,
use a fresh test binary process for each sample when collecting RSS.

```sh
go test ./internal/source -run '^$' -bench '^BenchmarkMetadataRepeated200$' -benchtime=40x -benchmem
go test ./internal/source -run '^$' -bench '^BenchmarkMetadata304$/warm' -benchtime=20000x -benchmem
go test ./internal/archive -run '^$' -bench '^BenchmarkExtractSmallFiles$' -benchtime=1x -benchmem
go test ./internal/engine -run '^$' -bench '^BenchmarkPruneDownloads$' -benchtime=3x -benchmem
```

The HTTP 200 benchmark repeatedly returns the same 1 MiB body and ETag
from a loopback server. The rewrite count excludes initial population.
A zero count does not mean zero disk reads: large cache entries are still
loaded from disk. The ZIP contains 10,000 small stored files under 100
subdirectories. The download scan uses 10,000 recent files to keep the input
stable across iterations. Fixture creation and cleanup are outside measured
Go time but are included in process peak RSS.

## Large files and resource lifetime

```bash
go test . -run TestSDKCloseReleasesIdleConnections -count=10
go test ./internal/install -run TestInterruptedSwapJournal
go test ./internal/delta -run '^$' -bench '^BenchmarkApplyGiB$' -benchmem -benchtime=1x
```

The benchmark reconstructs a synthetic GiB into a discard sink. B/op measures
Go allocations, not peak RSS or physical disk traffic. Journal tests recreate
interrupted on-disk states rather than cutting power to a machine.
