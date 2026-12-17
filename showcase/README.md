# WML Showcase

WML Showcase has two complementary modes:

- the **interactive demo app** in [`app/`](app) (`go run ./showcase/app`), a
  loopback web UI that walks the WML Kit state machine with real SDK calls and
  temporary signed feeds (see [`docs/zh/showcase.md`](../docs/zh/showcase.md));
- the **evidence runner** in [`cmd/wml-showcase`](../cmd/wml-showcase) described
  below, which records reproducible scenario output for CI and the website.

Curated, runnable integration journeys recorded against a real signed loopback
feed.

- [`catalog.json`](catalog.json) — scenario titles, summaries, verified claims,
  repository files and re-run commands.
- [`results.json`](results.json) — latest recorded evidence (platform, Go
  version, durations, verified claims, output lines, observed state).
- [`hosts/`](hosts) — minimal Go, Python and Node.js host programs.

Run every scenario from the repository root:

```bash
go run ./cmd/wml-showcase
go run ./cmd/wml-showcase --only rollback-drill,snapshot-integrity
go run ./cmd/wml-showcase --list
```

The runner builds `wml-update`, generates a fresh Ed25519 key, publishes
releases through the project's own `publish` tooling, serves them over loopback
HTTP and uses throwaway target/state directories. Nothing touches the repository
tree or a real installation.

Crash recovery, injected network faults, concurrent writers and soak runs live
in the stability lab (`go run ./cmd/wml-lab --quick`). See
[`docs/showcase.md`](../docs/showcase.md) and
[`docs/stability-lab.md`](../docs/stability-lab.md).

The public page is rendered from the catalog and results at deploy time by
`scripts/assemble-site.py`.

## Interactive demo app

`showcase/app` is a standalone local web application that demonstrates the WML
Kit modules and the update state machine using only the public WML Core Go SDK.
It creates a temporary Ed25519-signed feed, a throwaway install target and a
loopback UI with token authentication; nothing touches the repository or a real
installation.

```bash
go run ./showcase/app
go run ./showcase/app -no-open -scenario integrity
```

See the detailed Chinese guides:
[WML Kit design](../docs/zh/kit.md) and
[WML Showcase demo app](../docs/zh/showcase.md).
