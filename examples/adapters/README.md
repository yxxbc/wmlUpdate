# Adapter mock scenario contract

`cmd/wml-adapter-mock` (Go, stdlib only) and
`examples/adapters/python/mock_adapter.py` (Python, stdlib only) implement the
`wml-update-adapter/v1` stdin/stdout NDJSON protocol and share this scenario
JSON contract. Keep the two implementations in sync when adding fields.

A real reference adapter for Spark Store / APTSS is in
[`spark_aptss/`](spark_aptss/README.md); it uses real system commands and does
not share the mock scenario contract.

Run either mock with the same scenario file:

```bash
go run ./cmd/wml-adapter-mock --scenario examples/adapters/mock-scenario.json
WML_ADAPTER_SCENARIO=examples/adapters/mock-scenario.json \
  python3 examples/adapters/python/mock_adapter.py
```

The default scenario file is `examples/adapters/mock-scenario.json`. Requests
without `--scenario`/`WML_ADAPTER_SCENARIO` use built-in `normal` defaults
(`org.example.mock`, manager id `mock.manager`, candidate `1.0.0 -> 2.0.0`).

## Scenario fields

| Field | Meaning |
| --- | --- |
| `schema_version` | `1` (or omitted) |
| `descriptor` | Raw Descriptor returned by `describe`; defaults to a valid v1 descriptor. `capabilities.cancel` controls default `cancel.accepted`; `capabilities.rollback` controls the default rollback outcome. |
| `describe`, `discover`, `plan`, `apply`, `status`, `cancel`, `rollback`, `refresh` | Per-operation behaviour objects (see below) plus operation data. |
| `record_path` | Optional path. Every received request and terminal response is appended as one JSON line, so tests can assert adapter call counts and inspect the exact `input.plan`. |

Behaviour fields available on every operation:

| Field | Meaning |
| --- | --- |
| `events` | Array of event objects emitted before the terminal response (for example `progress`, `log`, `warning`). `request_id` is injected. |
| `delay_ms` | Delay before the terminal response. For `apply` the delay is interruptible by `cancel`. |
| `hang` | Never send a terminal response (block until the request is cancelled or the process is killed). |
| `error` | Error object `{code,message,retryable,state_modified}` returned as an `error` event instead of `result`. |
| `invalid_json` | Write a truncated non-JSON stdout line instead of a response. |
| `oversized_line_bytes` | Write one JSON log line at least this many bytes long. |
| `exit_code` | Flush stdout and exit the process with this code instead of responding (used for crash/non-zero-exit cases). |
| `extra_terminal` | Emit a duplicate `result` event after the terminal response. |
| `after_terminal` | Raw event objects written after the terminal response (for example an event with an unknown `request_id`). |

## Per-operation data

- `discover.candidates`: candidate array returned by `discover`. Omit it for
  the default candidate; an explicit `[]` means `up_to_date`. The first
  candidate becomes the default source for `plan` and `apply` results.
- `plan.template`: raw plan object used as the base (string values support
  `{{target_id}}`, `{{package_id}}`, `{{current_version}}`,
  `{{available_version}}`, `{{channel}}`, `{{manager_id}}`, `{{plan_id}}` and
  `{{expires_at}}`). Without a template a scoped single-target plan is derived.
- `plan.plan_id`, `plan.expires_at`, `plan.expires_in_ms` (default `300000`;
  negative values produce an already-expired plan), `plan.targets`,
  `plan.changes`, `plan.download_size`, `plan.requires_privilege`,
  `plan.warnings`: overrides for the generated plan. Set `changes` to a
  non-scoped/remove/downgrade entry to exercise `plan_invalid` rejection.
- `apply.status`, `apply.state_modified`, `apply.warnings`, `apply.result`:
  apply success data; `apply.result` overrides the whole `ApplyResult`.
- `apply.progress_steps`: convenience array of progress events emitted during
  apply (each item gets `type: "progress"` when missing).
- `apply.ignore_cancel`: when true, `cancel` is acknowledged but apply still
  completes after `delay_ms` (otherwise it returns a `cancelled` error).
- `status.result`, `rollback.result`, `refresh.result`: raw result data
  overrides.
- `cancel.accepted`: force the `accepted` boolean; otherwise it follows the
  cancel capability and only signals a known running operation.

## Protocol validation inside the mock

`plan` results are stored by `plan_id`. A normal `apply` verifies that
`input.plan` semantically equals the issued plan (rejecting drift with
`plan_invalid`), that the plan has not expired (`plan_expired`), and that the
operation id exists before running. It never re-selects a version from
`discover`; apply executes the supplied plan as-is. This lets conformance tests
prove the engine forwards the checked plan verbatim and never calls `apply`
after a plan-expiry or consumed-plan rejection (`record_path` shows zero apply
requests).

For malformed protocol tests, use `describe` with
`descriptor.protocol = "wml-update-adapter/v2"`, `invalid_json`, `oversized_line_bytes`,
`extra_terminal`, `after_terminal`, or `exit_code`. For cancellation/timing
tests, use `apply.delay_ms`/`hang`, `apply.ignore_cancel` and a concurrent
`cancel`/`status` request on the same stdin stream; both mocks dispatch each
request in its own goroutine/thread and serialize stdout writes.
