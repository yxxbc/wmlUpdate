# ADR 0008: External package-manager adapter protocol (WUAP v1)

- Status: accepted
- Date: 2026-12-17

## Context

The v1.4.0 ownership policy (`install.update_policy`) can **block** WML from
overwriting a package-managed installation, but it cannot ask the native manager
to perform the update. Distribution builds therefore have no safe, verifiable
path to check and apply updates through the manager that owns them, and private
stores have no protocol at all.

We need an optional, local-only adapter boundary that:

- keeps WML Update's small SDK and existing update path unchanged when no
  adapters are configured;
- lets a configured adapter discover, plan and apply a **scoped** update using
  the native manager's own permissions, dependencies, signing and transaction
  rules;
- never falls back to WML's overwrite installer after an adapter route is chosen;
- keeps checked snapshots exact: `Check` is read-only, `Apply` uses the exact
  plan from the check;
- requires no daemon, cloud account, second device, elevation, or new runtime
  dependency in WML itself.

## Decision

### D1. Compatibility and configuration

Keep `schema_version: 1`; add the optional top-level `manager_adapters` array
(max 16 items). Older clients reject this field because configuration parsing is
strict, so documentation states that adapters require a matching WML version.
New clients continue to read all existing v1 configurations unchanged.

Each item has `id`, `enabled` (default **false**), `transport` (`exec`, the only
v1 transport), `command` (absolute executable path), `args`, `timeout` (positive
duration, default `30m`) and optional `env`. Unknown fields are rejected.
`id` must contain a dot and is unique. Enabled adapters must not claim the same
`manager_id`; duplicate declarations fail configuration/loading. The JSON
Schema is [`schema/config.schema.json`](../../schema/config.schema.json).

### D2. Boundaries and naming

The protocol is `wml-update-adapter/v1` (WUAP v1). New concepts are
`PackageManagerAdapter`, `AdapterRegistry` and `BackendRouter`. The protocol
implementation lives in `internal/adapter`; routing stays in `internal/engine`
and reuses ownership detection rather than replacing it. `Source Provider`,
`Install Strategy`, downloading, archive extraction, signatures and WML
transaction journals are not rewritten.

Public API changes are additive only: `New`, `Check`, `Apply`, `Close`,
`DetectManager`, `ManagedError`, existing error codes, CLI commands and
NDJSON/HTTP request fields keep their names and semantics. No new required
command or daemon is introduced.

### D3. Stable manager IDs vs display names

Ownership detection returns a stable, case-sensitive `ManagerInfo{ID, Name}`.
Known layouts/queries map to fixed IDs (`homebrew`, `snap`, `flatpak`, `nix`,
`macports`, `fink`, `guix`, `termux`, `mac-app-store`, `conda`, `msys2`,
`cygwin`, `scoop`, `chocolatey`, `winget`, `windowsapps`,
`node-package-manager`, `cargo`, `pipx`, `uv`, `asdf`, `mise`, `sdkman`,
`dpkg`, `rpm`, `pacman`, `apk`, `xbps`) while `Name` keeps the existing display
string. `ManagedError.Manager` continues to expose the display name.

An adapter matches only when its enabled descriptor lists the exact owner ID in
`manager_ids`. `DetectManager`'s returned string is a candidate ID and name; for
example it must return `spark.aptss` to route to a Spark adapter. The router
never infers a front-end from an underlying database (`dpkg` does not imply
`spark.aptss`). `install.update_policy=managed` may configure `install.manager`
as either a known display name or a stable ID; routing matches the configured
value (and the known display-name mapping) exactly.

### D4. Routing and compatibility matrix

| `install.update_policy` | No enabled adapters | Enabled adapters |
| --- | --- | --- |
| `disabled` | Existing behavior: check/fetch blocked with `updates_disabled` | Same |
| `self` | Existing native path | Native path (adapters never auto-take-over) |
| `managed` | Existing behavior | Resolve owner from `install.manager`; match adapter → adapter route; no match → existing `package_managed` for mutations and existing check/fetch behavior |
| `auto` | Zero added detection: exact existing path | Detect ownership only when routing needs it (including read-only check); match → adapter; no match → existing behavior; detection errors remain `manager_detection` |

Once an adapter route is selected, **any failure stays on that route**: WML
never falls back to native download/install. If an owner is known and adapters
are enabled but the matching adapter is unavailable or describe fails, mutations
fail safely (`adapter_unavailable`) and checks do not claim a false result.
Without configured adapters, the existing ownership tests are a regression gate.

Operation matrix for adapter routes:

| Operation | Behavior |
| --- | --- |
| `Check` (read-only) | `discover` + `plan`; returns native `update_available`/`up_to_date` with optional backend/plan fields |
| `Update` / SDK `Apply` | Uses the checked plan or, inside the same lock for `Update`, discover + plan + apply |
| `Fetch` | `adapter_unsupported` (native managers own their repositories; there is no WML artifact to fetch) |
| `Rollback` | Allowed only when `capabilities.rollback` is true; otherwise `adapter_unsupported`; never uses WML backups |
| `MarkInstalled` | `adapter_unsupported` (must not fabricate manager state) |
| `UpdateOptions.Defer` / `WaitPIDs` | `adapter_unsupported` (WML helper is for WML transactions only) |
| `refresh` | Defined in the protocol; v1 does not trigger it implicitly and adds no mandatory command |

No adapter is an automatic source of system-wide upgrades or background
scheduling.

### D5. Checked snapshot = candidate + plan

`Check` saves the adapter ID/descriptor, owner, candidate, plan, expiry and an
unconsumed flag. The plan must be read-only to obtain. `Apply` re-validates the
same route, checks expiry and single-use state under the application lock, and
passes the **exact original plan** to `apply`. A consumed plan requires a new
`Check`; an expired plan returns `plan_expired` without silent re-planning.

Plan safety is conservative:

- require `capabilities.scoped_update == true`;
- the target change must match the candidate's `target_id` and
  `available_version`;
- additional changes may only be `upgrade` or `install` with valid `required_by`
  attribution; `remove`, `downgrade`, `replace` or unattributed extra targets
  are rejected as `plan_invalid`;
- warnings, download size, privilege requirement and all changes are exposed to
  the host for display/consent.

### D6. Protocol data contract

Transport is a configured absolute-path subprocess: one JSON request per line on
stdin, one JSON event per line on stdout, bounded diagnostics on stderr. Lines
are at most 1 MiB; empty/non-JSON/oversized lines are protocol errors. Unknown
fields are ignored for v1 additive compatibility; unknown `type`/`operation`,
missing required fields and out-of-range values are rejected. Each request has
exactly one terminal `result` or `error` event; later events for that request are
protocol errors. Requests are multiplexed by `request_id`, allowing concurrent
`status`/`cancel` while `apply` runs.

Requests: `{"protocol":"wml-update-adapter/v1","request_id":"...","operation":"describe|discover|plan|apply|status|cancel|rollback|refresh","input":{...}}`.

Events: `progress` (`phase`, `percent` 0–100), `log` (`level`, `message`),
`warning` (`message`), `result` (`data`), and `error`
(`{code,message,retryable?,state_modified?}`), all carrying `request_id`.

Operations:

| Operation | Input | Output |
| --- | --- | --- |
| `describe` | `{}` | `Descriptor` with protocol, namespaced `id`, name, version, non-empty unique `manager_ids`, and capability booleans (`discover`, `plan`, `apply`, `progress`, `status`, `cancel`, `rollback`, `batch`, `scoped_update`) |
| `discover` | `{app_id,current_version,targets,install_path?,channel?}` | `{candidates:[{target_id,name,current_version,available_version,channel,manager_id,summary?,native_reference?}]}`; single-application routing requires at most one candidate |
| `plan` | `{target_id,current_version,candidate,native_reference?}` | `UpdatePlan{plan_id,expires_at,targets[],changes[],download_size,requires_privilege,warnings[]}` |
| `apply` | `{operation_id,plan}` | `ApplyResult{status:"updated"|"up_to_date",operation_id,target_id?,package_id?,previous_version?,version?,warnings[],state_modified}` |
| `status` | `{operation_id}` | `{operation_id,status:"running"|"succeeded"|"failed"|"cancelled"|"unknown",error?}` |
| `cancel` | `{operation_id}` | `{operation_id,accepted}` |
| `rollback` | `{target_id?,package_id?,current_version?,requested_version?}` | `ApplyResult` |
| `refresh` | `{}` | `{refreshed,warnings?}` |

`native_reference` is stored and passed through verbatim (at most 64 KiB); WML
does not execute, interpret or log it. `expires_at` is a required RFC 3339
timestamp. The full JSON Schema, including enums and bounds, is
[`schema/adapter-protocol.schema.json`](../../schema/adapter-protocol.schema.json).
Validation limits mirrored in the schema: messages ≤ 4096 characters, up to 64
warnings/targets/manager IDs/args, up to 256 plan changes, up to 16 configured
adapters.

### D7. Process, transport and lifetime safety

- `command` must be an absolute path without newlines or NUL; arguments are an
  argv array; no shell, no PATH lookup, no relative command.
- The child receives only a minimal environment baseline (Unix: standard `PATH`,
  `HOME`, `USER`, locale, `XDG_*`, `DBUS_SESSION_BUS_ADDRESS`; Windows:
  `SystemRoot`, `ComSpec`, `PATHEXT`, user/temp directories, `ProgramFiles`),
  never the full host environment. `GITHUB_TOKEN`, `WML_UPDATE_TOKEN` and
  arbitrary host secrets are not inherited. Configured `env` values are
  explicit; `${VAR}` expansion fails when unset.
- Per-request timeouts: `describe`/`status`/`cancel` 15 s, `discover`/`plan`/
  `refresh` 2 minutes, `apply` uses the adapter's configured timeout (default
  30 m), always bounded by the caller context.
- Timeout, cancellation or `Close` terminates the process group/tree, waits a
  bounded interval, force-kills, reaps the child and releases pipes/goroutines.
  One unexpected crash may restart the adapter for a later operation; protocol
  version errors and failed describe do not loop.
- stderr is bounded and mapped to logs/warnings; it is never parsed as protocol
  and never pollutes stdout. Apply is never automatically retried.
- `Close` is idempotent, closes all adapter transports and is race-safe.

### D8. Errors, results, events and state

New additive stable codes (existing codes keep their semantics):

| Condition | WML code | CLI exit | HTTP |
| --- | --- | --- | --- |
| Adapter cannot start / describe fails / process dies mid-request | `adapter_unavailable` | 3 | 502 |
| Invalid JSON, oversized line, wrong protocol version, duplicate terminal event, malformed response/error, unknown `request_id` | `adapter_protocol` | 3 | 502 |
| Operation timeout | `adapter_timeout` | 3 | 504 |
| Unsupported capability/operation, `scoped_update=false`, `fetch`/`mark`/`defer` or rollback without capability | `adapter_unsupported` | 3 | 400 |
| Adapter ID/`manager_ids` conflict or backend changed between check and apply | `adapter_conflict` | 3 | 409 |
| Plan expired | `plan_expired` | 3 | 409 |
| Plan already consumed / repeated Apply | `plan_consumed` | 3 | 409 |
| Invalid plan structure/scope/version mismatch/destructive changes | `plan_invalid` | 3 | 409 |
| Adapter returned an `error` event or apply failed | `adapter_failed` | 5 | 502 |
| Owner detection failure / adapter unavailable safe-fail routing | Existing `manager_detection` / `package_managed` or the codes above | Existing values | Existing values |

Adapter errors preserve structured details additively: event errors may include
`adapter_id`, `adapter_code`, `retryable` and `state_modified`; old consumers
ignore them.

`Result` adds optional `backend{type:"package_manager",id,manager_id?}`,
`target{target_id?,package_id,version}`,
`plan{plan_id,expires_at,targets,changes,download_size,requires_privilege,warnings}`
and `operation_id`. Native results omit these fields. Status strings remain
`update_available`, `up_to_date`, `updated`; failures remain errors.

Adapter `progress`/`log`/`warning` events map to the existing event types without
changing the NDJSON/SSE envelope. On success, state records the installed
version, channel and `LastUpdate` with `Strategy:"package_manager"` plus additive
backend/adapter/manager/package/operation metadata; rollback records its result
version. Install authorization and plans are never persisted as reusable
credentials.

## Threat model and non-goals

Adapters are locally configured executables and are trusted to run with the
user's privileges, but their **stdout is untrusted input**: bounds, single
terminal event, strict field validation and plan scope checks apply. The host
environment is not leaked. A malicious adapter can still do whatever its user
could do; WML cannot sandbox a native package manager.

Out of scope for v1:

- automatic system-wide/batch upgrades or a package-list UI (`batch` is reserved);
- automatic index refresh or background daemon scheduling;
- WML download/install/backup/rollback fallback on adapter routes;
- remote metadata becoming a local command;
- cross-language conformance for Spark Store/APTSS/APM before public interfaces
  are researched and documented in a separate Phase 4 milestone;
- changing `New`/`Check`/`Apply`/`Close`, `DetectManager`, `ManagedError`, CLI
  command names or existing protocol request fields.

## Consequences

- Existing installations with no `manager_adapters` keep identical behavior and
  detection cost.
- Managed distributions gain an opt-in, local route to their own manager, with
  explicit failure codes and no silent overwrite fallback.
- WML must maintain one more versioned contract (WUAP v1), its JSON Schema, mock
  adapters and conformance tests.
- Users deploying adapter configuration must upgrade clients first because older
  strict parsers reject the additive field.

## References

- [WUAP v1 JSON Schema](../../schema/adapter-protocol.schema.json)
- [Configuration Schema](../../schema/config.schema.json)
- [Adapter guide (English)](../adapters.md) · [适配器指南（中文）](../zh/adapters.md)
- [Package manager compatibility](../package-managers.md)
- [Architecture](../architecture.md) · [Security model](../security.md)
- [Example configuration](../../examples/config/adapters.json)
