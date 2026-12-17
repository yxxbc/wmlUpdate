# WML Showcase

WML Showcase is a set of curated, runnable integration journeys. Instead of
screenshots or prose claims, each scenario executes host code against a real
loopback HTTP server, an Ed25519-signed manifest, a throwaway install target and
the actual `wml-update` binary, then records the output and observed state.

The public page is rendered from the recorded evidence at
[`wml.yxxbc.bid/showcase/`](https://wml.yxxbc.bid/showcase/). The source of truth
is:

- [`showcase/catalog.json`](https://github.com/yxxbc/wmlUpdate/blob/main/showcase/catalog.json) — scenarios, summaries and re-run commands;
- [`showcase/results.json`](https://github.com/yxxbc/wmlUpdate/blob/main/showcase/results.json) — the latest recorded run;
- `showcase/hosts/` — minimal Go, Python and Node.js host programs.

## Recorded scenarios

| Scenario | Surface | What it demonstrates |
| --- | --- | --- |
| `go-host-directory-update` | Go SDK | `Check`, `Apply` and transactional directory replacement with a retained backup |
| `python-sidecar-self-update` | NDJSON | Python adapter supervising the real CLI over line-delimited JSON |
| `node-sidecar-self-update` | NDJSON | Node.js ESM adapter supervising the same protocol |
| `rollback-drill` | NDJSON | Installing 2.0.0 and rolling back to the retained 1.0.0 tree |
| `snapshot-integrity` | Go SDK | Feed changes to 3.0.0 after `Check`; `Apply` still installs the checked 2.0.0 snapshot |
| `http-api-update-job` | HTTP API | `serve` ready token, 202 update job, SSE terminal event and job polling |

Each scenario uses fresh temporary paths and a newly generated signing key.
Nothing touches the repository tree or a real installation.

## Run it

From the repository root:

```bash
go run ./cmd/wml-showcase
```

Options:

| Flag | Meaning |
| --- | --- |
| `--only id[,id]` | Run selected scenario ids |
| `--out path` | Write the results JSON somewhere else |
| `--no-write` | Run and print the summary without updating `showcase/results.json` |
| `--list` | List scenario ids from the catalog |
| `--keep` | Keep the temporary workspace for inspection |
| `--quick` | Pass quick mode to the shared lab workspace |

The runner exits non-zero if any scenario fails. Python and Node.js scenarios
are reported as skipped when the interpreter is not installed; skipped is not
counted as verified.

Before running scenarios, the runner validates `showcase/catalog.json`: ids are
unique, every listed repository file exists, and every verified scenario has a
runner in `cmd/wml-showcase`.

## Evidence and honesty

`results.json` records the platform, Go version, timestamp, per-scenario
duration, verified claims, observed values (release version, backup count,
artifact name/size/SHA-256) and terminal output lines.

A single showcase run is **not** a multi-platform certification. It proves the
journeys on the recorded platform and commit. Crash recovery, network faults,
concurrent writers and soak behavior are covered separately by the
[stability lab](stability-lab.md); adapters are verified by the
[integration ecosystem](ecosystem.md) suite.

When you add a showcase scenario:

1. Add the runnable host or protocol exercise and its checks under
   `cmd/wml-showcase` (or `showcase/hosts/`).
2. Add a catalog entry with `title`, `summary`, `proves`, `files` and a re-run
   `command`.
3. Run `go run ./cmd/wml-showcase` and commit the updated `results.json` with
   the code change.

The website page reads the catalog and results at deploy time; no separate HTML
edit is required.

## Repository guides

The interactive loopback demo app (`showcase/app`) and the WML Kit design notes
are repository-only documents, not part of this online manual:

- [WML Kit design (中文)](https://github.com/yxxbc/wmlUpdate/blob/main/docs/zh/kit.md)
- [Showcase demo app (中文)](https://github.com/yxxbc/wmlUpdate/blob/main/docs/zh/showcase.md)

The hosted `/showcase/` page above renders recorded evidence from
`go run ./cmd/wml-showcase`; it is not the interactive local app.
