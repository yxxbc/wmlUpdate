# Node.js adapter

Zero-dependency Node.js 18+ ESM wrapper around `wml-update --json` and the
optional loopback HTTP API.

```js
import { ApiServer, WmlUpdateError, runUpdate } from "./wml-update.mjs";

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

`runUpdate()` accepts `timeoutMs`, an `AbortSignal` as `signal`, `onEvent` and
environment overrides. Failures reject with `WmlUpdateError` carrying `.code`,
`.exitCode` and `.events`. `ApiServer.start()` supervises `wml-update serve`
and exposes check, job, SSE and rollback helpers.

Run the conformance tests:

```bash
WML_UPDATE_BIN=/path/to/wml-update node ecosystem/node/test.mjs
```
