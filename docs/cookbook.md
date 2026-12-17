# Integration cookbook

Task-oriented patterns for host applications. The [integration guide](integration.md)
documents the protocols and the [Go SDK guide](sdk.md) the API; this page covers
the host-side decisions around scheduling, consent, restart and failure handling.

For complete runnable programs, see the
[examples](https://github.com/yxxbc/wmlUpdate/tree/main/examples).

## Choose the integration surface

| Host | Surface | Start with |
| --- | --- | --- |
| Go application | Go library | [Go host example](https://github.com/yxxbc/wmlUpdate/blob/main/examples/go-host/main.go), [SDK guide](sdk.md) |
| Non-Go process | Sidecar NDJSON | [Python](https://github.com/yxxbc/wmlUpdate/blob/main/examples/python/update.py), [Node.js](https://github.com/yxxbc/wmlUpdate/blob/main/examples/node/update.js), [C#](https://github.com/yxxbc/wmlUpdate/blob/main/examples/csharp/Update.cs), [shell](https://github.com/yxxbc/wmlUpdate/blob/main/examples/shell/update.sh) |
| Long-lived shell or multiple windows | Loopback HTTP API | [Python HTTP/SSE client](https://github.com/yxxbc/wmlUpdate/blob/main/examples/python/http_client.py), [integration guide](integration.md) |

The Go library is preferred when the host is Go. The sidecar keeps the engine in
one process and is the right default for Python, Node.js, C#, Java and shell
hosts. The loopback HTTP API is useful when several windows or a long-lived
desktop shell want asynchronous jobs, cancellation and SSE without rebuilding
the process integration.

## Host-owned scheduling in Go

WML Update does not start goroutines, timers or daemons. The host decides when
to check. Create one `Updater` for the process lifetime and pass the version
compiled into the running application so concurrent checks can share one
discovery flight:

```go
u, err := wmlupdate.New(wmlupdate.Options{
    ConfigPath:     "updater.json",
    CurrentVersion: appVersion,
    CoalesceChecks: true,
    Events:         ui.Enqueue,
})
if err != nil { return err }
defer u.Close()
```

A typical desktop or CLI host checks once at startup and then on a timer:

```go
func run(ctx context.Context, u *wmlupdate.Updater) error {
    if err := checkOnce(ctx, u); err != nil {
        return err
    }
    ticker := time.NewTicker(6 * time.Hour)
    defer ticker.Stop()
    for {
        select {
        case <-ctx.Done():
            return nil
        case <-ticker.C:
            if err := checkOnce(ctx, u); err != nil {
                log.Printf("update check failed [%s]: %v", wmlupdate.Code(err), err)
            }
        }
    }
}
```

- Use `signal.NotifyContext` or the host's shutdown context so in-flight checks
  and downloads stop when the application exits.
- Call `Check` on the host schedule; do not create an `Updater` per check. HTTP
  connection reuse and the in-memory metadata cache are tied to it.
- `Check` is read-only and safe to call concurrently. With `CoalesceChecks`,
  overlapping calls with the same explicit `CurrentVersion` share one discovery
  operation; each caller still receives its own snapshot and can cancel its own
  wait.
- Keep `Apply` serialized by the host (or let the per-application file lock
  serialize it). A second mutating call fails with `locked` while the first is
  running.

The full pattern is in
[examples/go-host](https://github.com/yxxbc/wmlUpdate/blob/main/examples/go-host/main.go).

## User consent, events and progress

`Check` only discovers and selects. `Apply` downloads, verifies and installs the
exact snapshot returned by `Check`. Present the release notes and let the host
decide when the user is ready:

```go
update, err := u.Check(ctx)
if err != nil || !update.Available {
    return err
}
if !confirm(update.Version, update.Notes, update.Mandatory) {
    return nil
}
result, err := u.Apply(ctx, update, wmlupdate.ApplyOptions{})
```

- `update.Notes`, `Mandatory`, `Channel` and `Prerelease` are UI hints. The
  library and CLI do not force installation when `Mandatory` is set.
- An `Update` value is an opaque snapshot tied to the `Updater` that created
  it. Do not serialize it, send it across process boundaries or reuse it with a
  different `Updater`.
- If the user postpones an update, check again on the host schedule instead of
  storing the snapshot indefinitely. The next `Check` revalidates the source.
- `Options.Events` runs synchronously on the updater goroutine. Marshal events
  to your UI thread or event loop and return quickly. Dropping superseded
  progress frames is fine; do not drop warnings.
- Run the download on a goroutine (or a worker owned by the host) while the UI
  thread stays responsive. Cancel the call's context for a user cancel; a
  cancelled `Apply` can be retried with a fresh `Check`.

## Windows deferred apply and restart policy

On Windows, a running executable and loaded DLLs cannot be replaced. Use
deferred apply when the target is running:

```go
result, err := u.Apply(ctx, update, wmlupdate.ApplyOptions{
    Defer:    true,
    WaitPIDs: []int{os.Getpid()},
})
```

For `Defer`, the call stages the update, copies the helper outside the managed
directory, starts it detached and returns `StatusApplyScheduled`. The host
should exit promptly; the helper waits for the listed PIDs, applies the
journaled transaction and relaunches only when `install.relaunch_path` is set.

- The library never calls `os.Exit` or restarts the process. The host decides
  whether to exit now, prompt the user or restart later.
- Pass the PIDs the helper should wait for. Usually this is the application
  process itself; add child processes that keep files open.
- On success the helper writes `<state_dir>/plans/<plan_id>.json.result`.
- On macOS and Linux, `StatusUpdated` is returned in-process. Restart when the
  host policy allows so the new binary is loaded.
- After `StatusUpdated`, the same `Updater` records the new version for its next
  `Check`; other processes should pass their actual running version.

## External and command installers

When your application already has its own installer or package integration, set
`install.type` to `external` or `command`:

- `external`: `Apply` verifies the artifact and returns `StatusDownloaded` with
  `ArtifactPath`. The host installer owns extraction, placement and rollback.
  After a successful install, record the state with
  `wml-update --config updater.json mark --version VERSION --sha256 SHA256` or
  pass the real running version on the next SDK call.
- `command`: the configured command receives the verified artifact and owns
  installation. Its rollback is its own responsibility; the journal is cleared
  with a warning if a command installer fails.

Do not mark an external installation complete before the installer succeeds,
and do not reuse an artifact path after replacing its cache directory.

## Sidecar supervision (NDJSON)

Spawn `wml-update` directly with an argv array, never through a shell string.
With `--json`:

- stdout contains only JSON objects, one per line; stderr carries diagnostics.
- Read stdout line by line while the process runs so progress is visible. Do
  not wait for exit before reading; a full pipe can stall the updater.
- Treat the terminal `result` or `error` event as authoritative and still check
  the process exit code.
- Cancel by closing the updater's context (or terminating the child); on
  Windows, pass `--defer --wait-pid <pid>` and exit the application promptly
  after `apply_scheduled`.

Keep timeouts around the whole operation and treat non-zero exits as failures
even if a partial log line was read. The language examples under
[examples](https://github.com/yxxbc/wmlUpdate/tree/main/examples) parse the same
event stream and show the expected terminal handling.

## Loopback HTTP jobs

A long-lived shell can supervise one `serve` process and share it across
windows:

```bash
wml-update --config updater.json --json serve
```

Read the single `ready` JSON line from stdout for the loopback URL. When the
server generates the token it appears once in that line; keep it in memory and
never log it. Supplying your own token with `--token-env` or `--token-file` keeps
it out of the ready line.

- `POST /v1/check` is synchronous and shares discovery for the same explicit
  `current_version`.
- `POST /v1/update` returns HTTP 202 with a job id. Only one mutating job
  (`update`, `fetch`, `rollback`) may run at once; a second returns HTTP 409
  `job_conflict`.
- Subscribe to `GET /v1/jobs/{id}/events` with SSE. Reconnect with
  `Last-Event-ID` to resume after a dropped stream. `POST
  /v1/jobs/{id}/cancel` requests cooperative cancellation.
- Jobs live in memory and disappear when the server restarts. Use `/v1/status`
  for durable installed state and `/v1/health` for liveness (no auth required).
- The default bind is loopback. `--allow-remote` requires TLS and additional
  authentication at a reverse proxy; no CORS policy is added.

See the runnable
[Python HTTP/SSE client](https://github.com/yxxbc/wmlUpdate/blob/main/examples/python/http_client.py)
for a complete example including Ctrl-C cancellation and server cleanup.

## Channels, mirrors and incomplete feeds

- Publish separate manifests or feeds per channel. A static manifest's
  `channel` must match the configured channel, and a stable client rejects a
  prerelease manifest.
- For GitHub Releases, `include_prerelease: true` (or a non-stable channel)
  includes prerelease tags; use separate feeds if beta and nightly need
  isolation.
- Ordered `chain` sources use the first source that returns a valid release;
  keep mirrors synchronized because a reachable stale mirror wins.
- `newest` checks sources concurrently and selects the highest platform-eligible
  release. If no eligible release can be established it returns
  `source_incomplete` instead of silently reporting an older release as the
  latest.
- `mirrors` health-scores leaf GitHub/static sources, migrates away from a
  failing mirror immediately and applies cooldown before probing it again. Health
  state is best-effort cache data; it changes availability only.
- Mirrors and fallback sources are untrusted for bytes: they may change
  availability, never the selected version or SHA-256. Never send tokens or
  configured source headers to another host.
- Frequent nightly feeds should use a dedicated manifest URL and unique
  monotonic versions; see [frequent releases](frequent-releases.md).

## Error and retry policy

| Code | Typical cause | Suggested host action |
| --- | --- | --- |
| `config` | Invalid `updater.json` or flags | Fix configuration; do not retry automatically |
| `source`, `network` | Network outage, rate limit, HTTP failure | Retry with backoff on the next schedule |
| `source_incomplete` | Incomplete feed or unusable candidate | Inform the user; retry later; do not claim up to date |
| `no_release`, `no_asset` | No eligible release for this platform | Show "no update" or check asset rules |
| `integrity` | Signature, checksum or size mismatch | Do not install; show an error and log the code |
| `install`, `rollback` | Filesystem or swap failure | Show recovery guidance; backup usually restored |
| `locked` | Another update process is running | Wait or retry later; only one mutator is allowed |
| `state`, `io` | State directory or disk I/O failure | Check permissions/disk space |
| `cancelled` | User or host cancelled | Stay quiet; retry when the user asks |
| `no_update` | `Apply` called without an available update | Re-run `Check` first |

Use `wmlupdate.Code(err)` in Go and `error.code` in JSON to branch on stable
codes. Do not retry `config` or `integrity` errors blindly, and never bypass
verification (`allow_unverified_assets`) in production to "make an update work".

## Test an integration locally

- `go run ./examples/playground` builds a temporary v1 app, a loopback manifest
  and a v2 archive, then runs `Check` and `Apply` through the public SDK. Use it
  as a smoke test and `go test ./... -race` for your host glue.
- To exercise the signed/self-hosted path, generate keys and publish a static
  feed with `wml-update keygen` and `wml-update publish`, serve it locally and
  point a temporary `updater.json` at the manifest. Use loopback HTTP and a
  temporary `state_dir` and install target; clean them up after the test.
- Useful CLI diagnostics before wiring a UI:
  `wml-update --config updater.json check --current-version 1.4.2`,
  `update --dry-run`, `fetch --output /tmp/app.zip` and `doctor`. Add `--os` and
  `--arch` to test another platform's asset rules without leaving your machine.
- Test the failure paths too: cancelled context, source unavailable, lock
  contention, checksum mismatch and Windows deferred apply. Keep the host's UI
  event bridge independent from the real network so prompt/progress logic can
  be unit-tested.

## Boundaries to keep

- Do not add a background scheduler, daemon or global updater to the host. The
  host owns the schedule, UI, process lifecycle and restart policy.
- Do not parse log prose or assume stdout contains only result events; with
  `--json`, stdout is an NDJSON protocol and diagnostics go to stderr.
- Do not call `Apply` without a fresh `Check` and do not reuse a checked
  `Update` across processes, `Updater` instances or restarts.
- Do not auto-apply a nightly manifest on a stable channel or promote a
  prerelease tag to stable clients without a deliberate promotion step.
- Do not log tokens, put them in URLs or forward them to mirror hosts.
- Do not disable hash or signature verification, or remove quarantine on a
  channel you do not control, to make an update work in production.
- Do not treat `+build` metadata as the only difference between versions.
  SemVer ordering ignores it; publish a unique patch or prerelease instead.
