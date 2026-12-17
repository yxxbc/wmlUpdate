# Integration ecosystem

WML Update has one engine and several supported ways to embed it. The ecosystem
page lists the stable surfaces, the official adapters that pass conformance
tests against a real CLI, and the machine-readable catalog you can use from
tooling.

The catalog lives at
[`ecosystem/catalog.json`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/catalog.json).
It is the source of truth for surface ids, adapter paths, test commands and
planned community integrations.

## Supported surfaces

| Surface | Best for | Protocol | Start with |
| --- | --- | --- | --- |
| **Go SDK** (`go-sdk`) | Go applications | In-process library | [Go SDK guide](sdk.md) |
| **Sidecar NDJSON** (`ndjson`) | Python, Node.js, Rust, Java, Ruby, Deno, Perl, Swift, C#, PHP, shell and other hosts | `wml-update --json` argv + line-delimited JSON | [Integration guide](integration.md#subprocess-ndjson) |
| **Loopback HTTP API** (`http-api`) | Long-lived desktop shells, multiple windows, SSE progress | Token-authenticated `serve` process | [Integration guide](integration.md#loopback-http-api) |
| **Portable handoff** (`handoff`) | Switching to another updater or back | Versioned JSON export | [Migration guide (中文)](migration.md) |
| **Release CLI** (`release-tooling`) | Publishing manifests, archives and signatures | `keygen`, `publish`, `verify` | [Self-hosting](self-hosting.md) |

All surfaces share the same engine, stable error codes and checked-snapshot
semantics. `Check` is read-only; `Apply` installs the exact checked release. No
surface adds a daemon, a global scheduler or a host restart policy.

## Official adapters

Adapters are thin, zero-dependency wrappers around the public sidecar protocols.
They supervise the process, parse events, expose typed errors and keep tokens
out of logs. They do not own UI, scheduling or restarts.

| Adapter | Language | Surfaces | Package | Minimum |
| --- | --- | --- | --- | --- |
| Python | Python | `ndjson`, `http-api` | [`ecosystem/python/wml_update`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/python/wml_update/__init__.py) | Python 3.9+ |
| Node.js | JavaScript (ESM) | `ndjson`, `http-api` | [`ecosystem/node/wml-update.mjs`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/node/wml-update.mjs) | Node.js 18+ |
| Rust | Rust | `ndjson` | [`ecosystem/rust/src/lib.rs`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/rust/src/lib.rs) | Rust 1.70+ |
| Ruby | Ruby | `ndjson`, `http-api` | [`ecosystem/ruby/wml_update.rb`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/ruby/wml_update.rb) | Ruby 3.0+ |
| Java | Java | `ndjson` | [`ecosystem/java/WmlUpdate.java`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/java/WmlUpdate.java) | Java 17+ |
| Deno | TypeScript/JavaScript | `ndjson`, `http-api` | [`ecosystem/deno/wml_update.mjs`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/deno/wml_update.mjs) | Deno 2.0+ |
| Perl | Perl | `ndjson` | [`ecosystem/perl/WmlUpdate.pm`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/perl/WmlUpdate.pm) | Perl 5.20+ (core modules) |
| Swift | Swift | `ndjson` | [`ecosystem/swift/WmlUpdate.swift`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/swift/WmlUpdate.swift) | Swift 5.9+ |
| C# | C# | `ndjson` | [`ecosystem/csharp/WmlUpdate.cs`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/csharp/WmlUpdate.cs) | .NET 8+ |
| PHP | PHP | `ndjson` | [`ecosystem/php/WmlUpdate.php`](https://github.com/yxxbc/wmlUpdate/blob/main/ecosystem/php/WmlUpdate.php) | PHP 8.1+ |

Rust, Java, Perl, Swift, C# and PHP currently wrap the NDJSON protocol with zero
third-party dependencies; HTTP/SSE client support is planned for them. Python,
Node.js, Ruby and Deno include both NDJSON and loopback HTTP/SSE clients.

### Python

Copy `ecosystem/python/wml_update` into your project or add the package dir to
`sys.path`:

```python
from wml_update import Server, WmlUpdateError, run

check = run("/path/to/wml-update", "updater.json", "check", current_version="1.0.0")
if check.status == "update_available":
    update = run("/path/to/wml-update", "updater.json", "update", current_version="1.0.0")
    print(update.result["current_version"])
```

For a supervised loopback server:

```python
with Server.start("/path/to/wml-update", "updater.json") as server:
    job = server.update("1.0.0")
    for event in server.events(job["id"]):
        print(event)
    print(server.wait_job(job["id"]))
```

`run()` accepts `timeout`, a `threading.Event` as `cancel`, and `on_event`.
Errors raise `WmlUpdateError` with `.code`, `.message`, `.exit_code` and
`.events`.

### Node.js

```js
import { ApiServer, WmlUpdateError, runUpdate } from "./ecosystem/node/wml-update.mjs";

const check = await runUpdate({
  binary: "/path/to/wml-update",
  config: "updater.json",
  command: "check",
  currentVersion: "1.0.0",
});
if (check.result.status === "update_available") {
  const update = await runUpdate({
    binary: "/path/to/wml-update",
    config: "updater.json",
    command: "update",
    currentVersion: "1.0.0",
  });
  console.log(update.result.current_version);
}
```

`runUpdate()` supports `timeoutMs`, an `AbortSignal` as `signal`, and `onEvent`.
`ApiServer.start({ binary, config })` starts `serve`, reads the ready line and
exposes check, job, SSE and rollback helpers.

### Rust

```rust
use std::path::Path;
use wml_update::run_update;

let outcome = run_update(
    Path::new("/path/to/wml-update"),
    Some(Path::new("updater.json")),
    "check",
    Some("1.0.0"),
)?;
if outcome.status() == "update_available" {
    println!("latest: {}", outcome.result.as_ref().unwrap().get("latest_version").unwrap().as_str().unwrap());
}
```

`run_update_with` additionally accepts a timeout, extra environment variables and
an `on_event` callback. Errors are `UpdateError` values with `code`, `exit_code`
and `events`.

### Ruby

```ruby
require_relative "ecosystem/ruby/wml_update"

check = WmlUpdate.run(binary: "/path/to/wml-update", config: "updater.json",
                      command: "check", current_version: "1.0.0")
if check.status == "update_available"
  update = WmlUpdate.run(binary: "/path/to/wml-update", config: "updater.json",
                         command: "update", current_version: "1.0.0")
  puts update.result["current_version"]
end
```

`WmlUpdate.run` accepts `timeout`, `cancel` (`#set?`), `on_event` and environment
overrides. `WmlUpdate::Server.start(binary:, config:)` supervises `serve` and
exposes check, job, SSE and rollback helpers. Errors raise `WmlUpdate::Error`
with `code`, `exit_code` and `events`.

### Java

```java
WmlUpdate.Outcome check = WmlUpdate.run(
    Path.of("/path/to/wml-update"),
    Path.of("updater.json"),
    "check",
    "1.0.0");
if ("update_available".equals(check.status())) {
    WmlUpdate.Outcome update = WmlUpdate.run(
        Path.of("/path/to/wml-update"), Path.of("updater.json"), "update", "1.0.0");
    System.out.println(update.result.get("current_version"));
}
```

`WmlUpdate.runWith` adds timeout, environment overrides and an event callback.
Failures throw `WmlUpdate.UpdateError` with `code`, `exitCode` and `events`.

## Verify the ecosystem

The catalog and all official adapters are verified against the real CLI by the
`ecosystem` suite in the stability lab:

```bash
go run ./cmd/wml-lab --suite ecosystem
```

Standalone adapter tests also work without the lab:

```bash
# build once (or set WML_UPDATE_BIN)
go build -o /tmp/wml-update ./cmd/wml-update
WML_UPDATE_BIN=/tmp/wml-update python3 -m unittest discover -s ecosystem/python -q
WML_UPDATE_BIN=/tmp/wml-update node ecosystem/node/test.mjs
WML_UPDATE_BIN=/tmp/wml-update cargo test --locked --manifest-path ecosystem/rust/Cargo.toml
WML_UPDATE_BIN=/tmp/wml-update ruby ecosystem/ruby/test_wml_update.rb
mkdir -p /tmp/wml-java && javac -d /tmp/wml-java ecosystem/java/WmlUpdate.java ecosystem/java/WmlUpdateTest.java \
  && WML_UPDATE_BIN=/tmp/wml-update java -cp /tmp/wml-java WmlUpdateTest
WML_UPDATE_BIN=/tmp/wml-update deno run --allow-run --allow-read --allow-write --allow-env --allow-net ecosystem/deno/test.mjs
WML_UPDATE_BIN=/tmp/wml-update perl ecosystem/perl/test_wml_update.pl
swiftc -swift-version 5 ecosystem/swift/WmlUpdate.swift ecosystem/swift/WmlUpdateTest.swift -o /tmp/wml-swift-test \
  && WML_UPDATE_BIN=/tmp/wml-update /tmp/wml-swift-test
WML_UPDATE_BIN=/tmp/wml-update dotnet run --project ecosystem/csharp/WmlUpdateTest.csproj -c Release
WML_UPDATE_BIN=/tmp/wml-update php ecosystem/php/test_wml_update.php
```

The lab checks that the catalog schema is valid, every referenced repository
path exists, and each adapter's own conformance test passes. Adapter tests skip
when the toolchain is unavailable.

## Catalog format

`ecosystem/catalog.json` has `schema_version: 1` and three lists:

- `surfaces`: shared protocol or library surfaces (`id`, `name`, `kind`,
  `status`, `languages`, `docs`, `entrypoint`, `examples`).
- `adapters`: maintained language adapters (`id`, `language`, `surfaces`,
  `status`, `package`, `tests`, `runner`, `minimum`, `description`).
- `community`: external SDKs, wrappers or hosts that use a public surface
  (`id`, `name`, `url`, `language`, `surface`, `status`, `contact`).

Allowed status values are `stable`, `official`, `verified`, `experimental` and
`planned`.

## Adding an integration

1. Implement it against a public surface only. Do not read WML private state,
   reuse an `Update` snapshot across processes, or add credentials to URLs.
2. Add a conformance test that drives a real `wml-update` binary. Adapter tests
   should be runnable with a single documented command.
3. Add an entry to `ecosystem/catalog.json` and ensure every path exists in the
   repository.
4. Run `go run ./cmd/wml-lab --suite ecosystem`, which validates the catalog
   and runs the adapter conformance tests.

Community entries list integrations maintained outside this repository. A
listing is not an endorsement; verify license, maintenance status and security
before adopting one.

## Compatibility

The catalog records the release line it describes (`version_line`, currently
`v1.4.0`). Adapters target the documented NDJSON and HTTP contracts; additive
protocol fields are ignored, while breaking changes require a major version as
described in the [versioning policy](https://github.com/yxxbc/wmlUpdate/blob/main/docs/versioning.md).
Pin the adapter version alongside the `wml-update` binary in production.
