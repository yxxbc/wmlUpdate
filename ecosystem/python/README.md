# Python adapter

Zero-dependency Python 3.9+ wrapper around `wml-update --json` and the optional
loopback HTTP API. Add this directory to `sys.path` and import `wml_update`.

```python
from wml_update import Server, WmlUpdateError, run

check = run("/path/to/wml-update", "updater.json", "check", current_version="1.0.0")
if check.status == "update_available":
    update = run("/path/to/wml-update", "updater.json", "update", current_version="1.0.0")
    print(update.result["current_version"])
```

`run()` accepts `timeout`, a `threading.Event` as `cancel`, `on_event` and
environment overrides. Failures raise `WmlUpdateError` with `.code`,
`.message`, `.exit_code` and `.events`. `Server.start()` supervises
`wml-update serve` and exposes check, job, SSE and rollback helpers.

Run the conformance tests:

```bash
WML_UPDATE_BIN=/path/to/wml-update python3 -m unittest discover -s ecosystem/python -q
```
