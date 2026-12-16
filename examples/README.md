# Examples

Small, runnable integrations for the supported surfaces. Copy the lifecycle and
error-handling patterns into your host; see the
[Go SDK guide](../docs/sdk.md), [integration guide](../docs/integration.md) and
[integration cookbook](../docs/cookbook.md) for the contracts and trade-offs.

| Example | Surface | Demonstrates |
| --- | --- | --- |
| [`playground`](playground) | Go SDK | Offline loopback update with `Check`, `Apply` and a temporary app tree |
| [`go-host`](go-host) | Go SDK | Host-owned timer, consent prompt, UI event bridge and Windows deferred apply |
| [`go`](go) | Go SDK | Minimal one-shot `Check` and `Apply` |
| [`go-cli`](go-cli) | NDJSON | Supervising the sidecar from Go |
| [`python/adopt.py`](python/adopt.py) | Portable JSON | Seed independent SQLite inventory, reject conflicts, no WML dependency |
| [`python/update.py`](python/update.py) | NDJSON | Python subprocess supervision |
| [`python/http_client.py`](python/http_client.py) | HTTP API | `serve` ready token, check, 202 job, SSE events and cancellation |
| [`node/update.js`](node/update.js) | NDJSON | Node.js subprocess supervision |
| [`csharp/Update.cs`](csharp/Update.cs) | NDJSON | C# subprocess supervision |
| [`shell/update.sh`](shell/update.sh) | NDJSON | Shell supervision |
| [`config`](config) | Configuration | GitHub, self-hosted, chain and newest templates |

## Run

The playground needs no external service:

```bash
go run ./examples/playground
```

The other examples take an `updater.json` configuration (start from
[`config/github.json`](config/github.json) or
[`config/self-hosted.json`](config/self-hosted.json)) and the running version:

```bash
go run ./examples/go-host -- --config updater.json --current-version 1.4.2
go run ./examples/go-host -- --config updater.json --current-version 1.4.2 --interval 0 --auto-approve
go run ./examples/go -- updater.json 1.4.2
go run ./examples/go-cli -- updater.json 1.4.2 /path/to/wml-update

python3 examples/python/update.py updater.json 1.4.2
python3 examples/python/http_client.py updater.json 1.4.2 /path/to/wml-update --yes
node examples/node/update.js updater.json 1.4.2
dotnet run --project examples/csharp -- updater.json 1.4.2
bash examples/shell/update.sh updater.json 1.4.2
```

Use temporary install targets and `state_dir` directories when trying examples.
Production self-hosted setups should configure a pinned Ed25519 public key; the
[configuration templates](config/README.md) explain the placeholders.
