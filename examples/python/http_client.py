#!/usr/bin/env python3
"""Drive a local wml-update HTTP API server and stream a job over SSE.

Usage:
    python3 http_client.py updater.json 1.4.2 [path/to/wml-update] [--yes]

The example starts `wml-update --config updater.json --json serve`, reads the
single ready JSON line with the generated loopback URL and token, performs
POST /v1/check, optionally asks for confirmation, starts POST /v1/update and
consumes GET /v1/jobs/{id}/events until the terminal result or error event.

Only the Python standard library is used. The token stays in memory and is
never printed. For a loopback HTTP test without TLS, use a loopback manifest
URL; see docs/integration.md for the full API contract.
"""

from __future__ import annotations

import argparse
import json
import os
import subprocess
import sys
import threading
import urllib.error
import urllib.request


class APIError(Exception):
    def __init__(self, status: int, code: str, message: str) -> None:
        super().__init__(f"{code}: {message}")
        self.status = status
        self.code = code
        self.message = message


def call(
    url: str,
    token: str,
    method: str,
    path: str,
    payload: dict | None = None,
    timeout: float = 30,
) -> object:
    data = None if payload is None else json.dumps(payload).encode("utf-8")
    headers = {"Authorization": "Bearer " + token}
    if data is not None:
        headers["Content-Type"] = "application/json"
    request = urllib.request.Request(url + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            raw = response.read()
            return json.loads(raw) if raw else None
    except urllib.error.HTTPError as exc:
        body = exc.read().decode("utf-8", "replace")
        try:
            parsed = json.loads(body)
            error = parsed.get("error") or {}
            code = error.get("code", f"http_{exc.code}")
            message = error.get("message", body or str(exc.reason))
        except json.JSONDecodeError:
            code = f"http_{exc.code}"
            message = body or str(exc.reason)
        raise APIError(exc.code, code, message) from None


def drain(stream) -> None:
    for _ in stream:
        pass


def start_server(binary: str, config: str) -> tuple[subprocess.Popen, str, str]:
    proc = subprocess.Popen(
        [binary, "--config", config, "--json", "serve"],
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=sys.stderr,
        text=True,
        encoding="utf-8",
        bufsize=1,
    )
    assert proc.stdout is not None
    line = proc.stdout.readline()
    ready = None
    if line:
        try:
            ready = json.loads(line)
        except json.JSONDecodeError:
            pass
    if (
        not isinstance(ready, dict)
        or ready.get("type") != "ready"
        or "url" not in ready
        or "token" not in ready
    ):
        stop_server(proc)
        raise RuntimeError("serve did not print a ready line with a generated token")
    threading.Thread(target=drain, args=(proc.stdout,), daemon=True).start()
    return proc, str(ready["url"]).rstrip("/"), str(ready["token"])


def stop_server(proc: subprocess.Popen) -> None:
    if proc.poll() is not None:
        return
    proc.terminate()
    try:
        proc.wait(timeout=5)
    except subprocess.TimeoutExpired:
        proc.kill()
        proc.wait()


def stream_job(url: str, token: str, job_id: str) -> int:
    request = urllib.request.Request(
        f"{url}/v1/jobs/{job_id}/events",
        headers={
            "Authorization": "Bearer " + token,
            "Accept": "text/event-stream",
        },
    )
    terminal = None
    data_lines: list[str] = []
    try:
        with urllib.request.urlopen(request, timeout=600) as response:
            for raw in response:
                line = raw.decode("utf-8").rstrip("\r\n")
                if line.startswith("id:"):
                    continue
                if line.startswith("data:"):
                    data_lines.append(line[5:].lstrip())
                    continue
                if line != "" or not data_lines:
                    continue
                event = json.loads("\n".join(data_lines))
                data_lines = []
                kind = event.get("type")
                if kind == "progress" and event.get("phase") == "download":
                    print(f"downloading: {event.get('percent', 0):.0f}%")
                elif kind == "warning":
                    print(f"warning: {event.get('message')}", file=sys.stderr)
                elif kind == "log":
                    print(f"[{event.get('phase', '')}] {event.get('message')}")
                elif kind == "result":
                    data = event.get("data") or {}
                    print(json.dumps(data, indent=2, ensure_ascii=False))
                    terminal = "result"
                elif kind == "error":
                    error = event.get("error") or {}
                    print(
                        f"update failed [{error.get('code')}]: {error.get('message')}",
                        file=sys.stderr,
                    )
                    terminal = "error"
    except KeyboardInterrupt:
        try:
            call(url, token, "POST", f"/v1/jobs/{job_id}/cancel", {}, timeout=5)
        except APIError as exc:
            print(f"cancel request failed: {exc}", file=sys.stderr)
        print("update cancelled", file=sys.stderr)
        return 130
    if terminal == "result":
        return 0
    if terminal == "error":
        return 1
    print("event stream ended without a terminal event", file=sys.stderr)
    return 1


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("config", help="path to updater.json")
    parser.add_argument("current_version", help="version of the running application")
    parser.add_argument(
        "binary",
        nargs="?",
        default=os.environ.get("WML_UPDATE", "wml-update"),
        help="path to wml-update (default: $WML_UPDATE or wml-update)",
    )
    parser.add_argument("--yes", action="store_true", help="start the update without prompting")
    parser.add_argument(
        "--wait-pid",
        type=int,
        action="append",
        default=[],
        help="request deferred apply waiting for this PID (Windows)",
    )
    args = parser.parse_args(argv)

    proc = None
    try:
        proc, url, token = start_server(args.binary, args.config)
        check = call(url, token, "POST", "/v1/check", {"current_version": args.current_version})
        if check.get("status") != "update_available":
            print(f"up to date: {args.current_version}")
            return 0
        print(
            f"update available: {check.get('current_version')} -> {check.get('latest_version')}"
        )
        if check.get("notes"):
            print(check.get("notes"))
        if not args.yes:
            answer = input("install now? [y/N] ").strip().lower()
            if answer not in ("y", "yes"):
                print("update postponed")
                return 0
        body: dict[str, object] = {"current_version": args.current_version}
        if args.wait_pid:
            body["defer"] = True
            body["wait_pids"] = args.wait_pid
        job = call(url, token, "POST", "/v1/update", body)
        print(f"job: {job.get('id')} ({job.get('status')})")
        return stream_job(url, token, str(job["id"]))
    except APIError as exc:
        print(f"API error [{exc.code}]: {exc.message}", file=sys.stderr)
        return 1
    except RuntimeError as exc:
        print(f"server error: {exc}", file=sys.stderr)
        return 1
    except KeyboardInterrupt:
        print("interrupted", file=sys.stderr)
        return 130
    finally:
        if proc is not None:
            stop_server(proc)


if __name__ == "__main__":
    raise SystemExit(main())
