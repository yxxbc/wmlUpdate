# Package manager adapters (WUAP v1)

**Optional, local-only.** WML Update can route update checks and installs to an
external package-manager adapter when `install.update_policy` says the target is
owned by another manager. Adapters are disabled by default; a configuration
without `manager_adapters` behaves exactly as before and adds no detection or
network work.

The protocol is `wml-update-adapter/v1`, also called **WUAP v1**. WML still owns
the configuration, ownership routing, application lock, checked snapshot,
progress events and result model. The adapter owns discovery and execution
through the native manager's own permissions, dependencies, signing and
transaction rules. WML never downloads or installs an artifact on an adapter
route.

Design record: [ADR 0008](https://github.com/yxxbc/wmlUpdate/blob/main/docs/adr/0008-package-manager-adapter-protocol.md) ·
JSON Schema: [`schema/adapter-protocol.schema.json`](https://github.com/yxxbc/wmlUpdate/blob/main/schema/adapter-protocol.schema.json).

## Configure

Add `manager_adapters` to the same strict `updater.json` (still
`schema_version: 1`):

```json
{
  "install": {
    "type": "file",
    "path": "/usr/bin/myapp",
    "update_policy": "managed",
    "manager": "spark.aptss"
  },
  "manager_adapters": [
    {
      "id": "org.example.spark-aptss",
      "enabled": true,
      "transport": "exec",
      "command": "/usr/libexec/wml-adapters/spark-aptss",
      "args": [],
      "timeout": "30m",
      "env": {}
    }
  ]
}
```

| Field | Required | Default | Meaning |
| --- | --- | --- | --- |
| `id` | yes | — | Stable namespaced adapter ID (must contain a dot); unique and must equal `describe.id` |
| `enabled` | no | `false` | Explicit opt-in; disabled adapters are never started |
| `transport` | no | `exec` | Only `exec` exists in v1 |
| `command` | yes | — | Absolute path to the executable. No shell, no PATH lookup, no relative paths, no newlines/NUL |
| `args` | no | `[]` | Argv array (up to 64 items, each ≤ 2048 characters) |
| `timeout` | no | `30m` | Positive apply timeout; describe/status/cancel and discover/plan/refresh use shorter protocol caps |
| `env` | no | `{}` | Explicit variables; values support `${VAR}` and fail configuration when the variable is unset |

Up to 16 adapters may be configured. The full schema is
[`schema/config.schema.json`](https://github.com/yxxbc/wmlUpdate/blob/main/schema/config.schema.json)
and a complete template is
[`examples/config/adapters.json`](https://github.com/yxxbc/wmlUpdate/blob/main/examples/config/adapters.json).

`manager_adapters` is an **additive** v1 field. Older WML versions reject the
configuration because unknown fields are rejected; upgrade the client/SDK before
shipping an adapter configuration. New clients keep reading old configurations.

## Routing and ownership

Ownership detection now distinguishes a stable **manager ID** from the existing
display name. Known layouts and query results map to fixed IDs such as
`homebrew`, `snap`, `flatpak`, `dpkg`, `rpm`, `pacman`, `apk`, `xbps`, `winget`,
`chocolatey`, `scoop`, `cargo`, `pipx`, `uv` and `node-package-manager`. An
adapter matches only when its descriptor lists that exact ID in `manager_ids`.
For example, `dpkg` never implies `spark.aptss`; a Spark adapter is selected only
when `install.manager` or `DetectManager` explicitly supplies `spark.aptss`.

| `install.update_policy` | No enabled adapters | Enabled adapters |
| --- | --- | --- |
| `disabled` | Blocks check/fetch with `updates_disabled` | Same |
| `self` | Native WML path | Native WML path (adapters do not auto-take-over) |
| `managed` | Existing `package_managed` behavior | Match owner from `install.manager` → adapter route; no match → existing behavior |
| `auto` | Exact existing behavior, no new detection | Detect ownership when routing needs it (including `Check`); match → adapter; no match → existing behavior |

**No fallback:** once an adapter route is selected, a failure never falls back to
WML overwriting the managed installation. If an owner is known, adapters are
enabled and the matching adapter is missing, broken or conflicting, mutations
fail with `adapter_unavailable`/`adapter_conflict` and checks do not report a
misleading result. Without configured adapters, existing detection and error
semantics are unchanged.

| Operation | Adapter route |
| --- | --- |
| `Check` | Read-only `discover` + `plan`; returns `update_available`/`up_to_date` with optional backend/plan fields |
| `Update` / SDK `Apply` | Uses the checked plan, or discover + plan + apply inside one lock for `Update` |
| `Fetch` | `adapter_unsupported` — there is no WML artifact to download |
| `Rollback` | Only when `capabilities.rollback` is true; otherwise `adapter_unsupported`; never uses WML backups |
| `MarkInstalled` | `adapter_unsupported` — must not fabricate native-manager state |
| `Defer` / `WaitPIDs` | `adapter_unsupported` — the WML helper is for WML transactions only |
| `refresh` | Protocol operation exists; v1 does not trigger it implicitly |

## Checked snapshot and plan safety

`Check` calls `discover` and, when a candidate exists, `plan`. Both must be
read-only. The candidate and the exact plan are retained in the checked snapshot;
`Apply` re-validates the same adapter route and passes the **original plan**
unchanged to `apply`. A plan has an RFC 3339 `expires_at` and is single-use:

- expired plan → `plan_expired`, no silent re-planning;
- repeated `Apply` on the same checked update → `plan_consumed`, adapter `apply`
  is not called again;
- changed adapter/route/manager → `adapter_conflict`;
- capabilities must include `scoped_update`; otherwise `adapter_unsupported`.

Plan scope is conservative. The target change must match the candidate's
`target_id` and `available_version`. Extra package changes are accepted only as
`upgrade` or `install` with valid `required_by` attribution. `remove`,
`downgrade`, `replace` or unattributed extra targets are rejected as
`plan_invalid`. Warnings, `download_size`, `requires_privilege` and all changes
are exposed to the host for display and consent.

`native_reference` is opaque JSON passed through verbatim (≤ 64 KiB). WML does
not interpret, execute or log it.

## Protocol

WML launches the configured executable with an argv array (no shell) and speaks
newline-delimited JSON:

- **stdin**: one request object per line;
- **stdout**: events, one JSON object per line, at most 1 MiB per line;
- **stderr**: bounded diagnostics only (mapped to logs/warnings, never parsed as
  protocol).

Unknown fields are ignored for v1 additive compatibility. Empty lines, invalid
JSON, oversized lines, unknown `type`/`operation`, missing required fields,
unknown `request_id` events and duplicate terminal events are protocol errors.
Every request has exactly one terminal `result` or `error` event. Requests are
multiplexed by `request_id`, so `status`/`cancel` can run while `apply` is in
progress.

```json
{"protocol":"wml-update-adapter/v1","request_id":"r1","operation":"discover","input":{"app_id":"com.example.myapp","current_version":"1.4.2","targets":["com.example.myapp"],"channel":"stable"}}
```

```json
{"type":"progress","request_id":"r2","phase":"download","percent":45}
{"type":"log","request_id":"r2","level":"info","message":"running native transaction"}
{"type":"warning","request_id":"r2","message":"package index is 12 hours old"}
{"type":"result","request_id":"r2","data":{"status":"updated","operation_id":"op-1","warnings":[],"state_modified":"yes"}}
{"type":"error","request_id":"r1","error":{"code":"dependency_conflict","message":"held packages: libfoo","retryable":false,"state_modified":"no"}}
```

### Operations

| Operation | Input | Result `data` |
| --- | --- | --- |
| `describe` | `{}` | `Descriptor` (`protocol`, namespaced `id`, `name`, `version`, `manager_ids[]`, `capabilities`) |
| `discover` | `{app_id, current_version, targets[], install_path?, channel?}` | `{candidates:[{target_id, name, current_version, available_version, channel, manager_id, summary?, native_reference?}]}` |
| `plan` | `{target_id, current_version, candidate, native_reference?}` | `{plan_id, expires_at, targets[], changes[{package_id, action, from?, to?, required_by?, reason?}], download_size, requires_privilege, warnings[]}` |
| `apply` | `{operation_id, plan}` | `{status:"updated"|"up_to_date", operation_id, target_id?, package_id?, previous_version?, version?, warnings[], state_modified}` |
| `status` | `{operation_id}` | `{operation_id, status:"running"|"succeeded"|"failed"|"cancelled"|"unknown", error?}` |
| `cancel` | `{operation_id}` | `{operation_id, accepted}` |
| `rollback` | `{target_id?, package_id?, current_version?, requested_version?}` | `ApplyResult` |
| `refresh` | `{}` | `{refreshed, warnings?}` |

`Describe` must return all nine capability booleans: `discover`, `plan`, `apply`,
`progress`, `status`, `cancel`, `rollback`, `batch` and `scoped_update`. `batch`
is reserved for future versions; v1 routes single applications and requires at
most one candidate. Validation limits are mirrored in the
[JSON Schema](https://github.com/yxxbc/wmlUpdate/blob/main/schema/adapter-protocol.schema.json):
messages ≤ 4096 characters, up to 64 warnings/targets/manager IDs/args and up to
256 plan changes.

## Results, events and state

On adapter routes, the engine `Result` / CLI `result.data` keeps all existing
fields and adds optional:

- `backend`: `{"type":"package_manager","id":"org.example.spark-aptss","manager_id":"spark.aptss"}`;
- `target`: `{"target_id":"...","package_id":"...","version":"..."}`;
- `plan`: the validated plan (id, expiry, targets, changes, download size,
  privilege requirement, warnings);
- `operation_id`: the stable ID used for the native operation.

Native (non-adapter) results omit these fields. Status strings stay
`update_available`, `up_to_date` and `updated`; failures are errors with stable
codes.

Adapter `progress`, `log` and `warning` events map onto the existing NDJSON/SSE
event envelope unchanged. Error events may include additive
`adapter_id`, `adapter_code`, `retryable` and `state_modified` fields.

After a successful adapter update, state records the new installed version,
channel and `LastUpdate` with `Strategy: "package_manager"` plus optional
backend/adapter/manager/package/operation metadata. Plans and installation
authorization are never persisted as reusable credentials.

## Errors

| Condition | Code | CLI exit | HTTP |
| --- | --- | --- | --- |
| Adapter cannot start, describe fails, or process exits mid-request | `adapter_unavailable` | 3 | 502 |
| Invalid JSON/oversized line, wrong protocol version, malformed response, duplicate terminal or unknown `request_id` | `adapter_protocol` | 3 | 502 |
| Operation timeout | `adapter_timeout` | 3 | 504 |
| Capability/operation unsupported (`scoped_update=false`, `fetch`, `mark`, `defer`, rollback without capability) | `adapter_unsupported` | 3 | 400 |
| Adapter ID/`manager_ids` conflict or backend changed between check and apply | `adapter_conflict` | 3 | 409 |
| Plan expired | `plan_expired` | 3 | 409 |
| Plan already consumed / repeated apply | `plan_consumed` | 3 | 409 |
| Invalid plan structure/scope/version or destructive change | `plan_invalid` | 3 | 409 |
| Adapter returned an `error` event or apply failed | `adapter_failed` | 5 | 502 |
| Ownership detection failure | `manager_detection` | Existing | Existing |

Native ownership failures keep `package_managed` and `updates_disabled` as
before. See [package manager compatibility](package-managers.md) and the
[integration error table](integration.md#error-codes-and-exit-codes).

## Security and limits

- Absolute `command`, argv array, no shell and no PATH lookup. Adapter `stdout`
  is untrusted input and is validated and bounded.
- Minimal inherited environment. Host secrets such as `GITHUB_TOKEN` and
  `WML_UPDATE_TOKEN` are not passed; configured `env` is explicit
  (`${VAR}` expansion fails when unset).
- Per-request timeout caps: 15 s for `describe`/`status`/`cancel`, 2 minutes for
  `discover`/`plan`/`refresh`, configured timeout (default 30 minutes) for
  `apply`, all additionally bounded by the caller context.
- On timeout, cancellation or `Close`, WML terminates the adapter's process
  group/tree, waits briefly, then force-kills and reaps it. `Close` is
  idempotent and race-safe. Failed apply operations are never automatically
  retried.
- stderr is bounded and converted to diagnostics; it is never parsed as protocol
  and never pollutes stdout.
- The adapter is a locally configured executable trusted to run with the user's
  privileges. WML cannot sandbox a native package manager or replace its
  authorization and dependency rules.

## Writing an adapter

1. Implement `describe` first: return the protocol ID, the configured ID,
   capabilities and exact `manager_ids`. Keep `discover`/`plan` read-only.
2. Implement `discover` → `plan` → `apply` for one scoped target. Return `plan`
   fields exactly as declared; validate the incoming `plan_id`, expiry and target
   in `apply`, and never perform work outside the plan.
3. Emit at most one terminal `result`/`error` per `request_id`; send diagnostics
   to stderr. Map native failures to stable error codes, `retryable` and
   `state_modified`.
4. Respect native privileges and dependencies. Do not prompt or elevate from the
   adapter itself unless the native manager normally does so; report
   `requires_privilege` in the plan instead.
5. Test against a real `wml-update` binary and the conformance suite/mock
   adapters shipped in this repository. Cover success, up-to-date, error,
   timeout, invalid protocol, expiry, consumed plan, dependency conflict,
   permission denied, cancellation and crash/exit.

The repository conformance suite drives both the Go and Python mock adapters
through the real engine:

```bash
go test ./internal/engine -run 'TestAdapterConformanceMocks' -v
go test ./internal/engine -run 'TestAdapterIntegration|TestAdapterPythonMock' -v
python3 examples/adapters/spark_aptss/test_adapter.py -v
```

Out of scope for v1: automatic system-wide/batch upgrades, automatic index
refresh or background scheduling, remote metadata as local commands, and a
bundled APM/amber-pm reference adapter. A Spark Store/APTSS example adapter
lives in [`examples/adapters/spark_aptss/`](https://github.com/yxxbc/wmlUpdate/blob/main/examples/adapters/spark_aptss/README.md);
it was live-validated against Spark Store 5.3.9 on Linux Mint 27, declares no
rollback, and rejects non-SemVer Debian versions. An APM adapter is not
implemented. The source-level interface research is recorded in the
repository-only
[Spark Store / APTSS / APM research](https://github.com/yxxbc/wmlUpdate/blob/main/docs/adapters/spark-research.md).
