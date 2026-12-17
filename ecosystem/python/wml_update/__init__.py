"""Zero-dependency Python adapter for the WML Update sidecar.

The adapter wraps the ``wml-update --json`` NDJSON protocol and the optional
loopback HTTP API. It owns process supervision and typed errors; it never
starts a background scheduler or restarts a host application.
"""

from __future__ import annotations

import json
import os
import queue
import subprocess
import threading
import time
import urllib.error
import urllib.request
from dataclasses import dataclass, field
from typing import Any, Callable, Iterable, Iterator, Optional

__all__ = [
    "WmlUpdateError",
    "Outcome",
    "run",
    "Server",
]

_EXIT_CODES = {
    2: "config",
    3: "source",
    4: "integrity",
    5: "install",
    6: "locked",
    130: "cancelled",
}


class WmlUpdateError(RuntimeError):
    """A stable updater failure with a machine-readable code."""

    def __init__(
        self,
        code: str,
        message: str,
        exit_code: Optional[int] = None,
        events: Optional[list[dict[str, Any]]] = None,
    ) -> None:
        super().__init__(message)
        self.code = code
        self.message = message
        self.exit_code = exit_code
        self.events = events or []


@dataclass
class Outcome:
    """Result of a completed updater command."""

    result: Optional[dict[str, Any]] = None
    events: list[dict[str, Any]] = field(default_factory=list)
    exit_code: int = 0
    argv: list[str] = field(default_factory=list)
    stderr: str = ""

    @property
    def status(self) -> str:
        if isinstance(self.result, dict):
            return str(self.result.get("status") or "")
        return ""


def _argv(
    binary: str,
    config: Optional[str],
    command: str,
    current_version: Optional[str],
    extra: Iterable[str],
) -> list[str]:
    argv = [str(binary)]
    if config is not None:
        argv += ["--config", str(config)]
    argv += ["--json", command]
    if current_version is not None:
        argv += ["--current-version", str(current_version)]
    argv += [str(item) for item in extra]
    return argv


def run(
    binary: str,
    config: Optional[str],
    command: str = "check",
    *,
    current_version: Optional[str] = None,
    extra: Iterable[str] = (),
    timeout: Optional[float] = None,
    cancel: Optional[Any] = None,
    on_event: Optional[Callable[[dict[str, Any]], None]] = None,
    env: Optional[dict[str, str]] = None,
) -> Outcome:
    """Run one updater command and return its terminal result.

    ``cancel`` may be a ``threading.Event``. ``on_event`` receives every parsed
    NDJSON event in arrival order and must return quickly.
    """

    if cancel is not None and cancel.is_set():
        raise WmlUpdateError("cancelled", "cancelled by caller")
    argv = _argv(binary, config, command, current_version, extra)
    proc_env = os.environ.copy()
    if env:
        proc_env.update(env)
    try:
        proc = subprocess.Popen(
            argv,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
            text=True,
            encoding="utf-8",
            errors="replace",
            bufsize=1,
            env=proc_env,
        )
    except OSError as exc:
        raise WmlUpdateError("config", f"cannot start updater: {exc}") from exc

    stderr_parts: list[str] = []

    def drain_stderr() -> None:
        try:
            assert proc.stderr is not None
            for line in proc.stderr:
                stderr_parts.append(line)
        except Exception:
            pass

    lines: "queue.Queue[Optional[str]]" = queue.Queue()

    def read_stdout() -> None:
        try:
            assert proc.stdout is not None
            for line in proc.stdout:
                lines.put(line)
        except Exception:
            pass
        finally:
            lines.put(None)

    stderr_thread = threading.Thread(target=drain_stderr, daemon=True)
    stderr_thread.start()
    threading.Thread(target=read_stdout, daemon=True).start()

    events: list[dict[str, Any]] = []
    result: Optional[dict[str, Any]] = None
    failure: Optional[tuple[str, str]] = None
    deadline = None if timeout is None else time.monotonic() + timeout

    def close_pipes() -> None:
        for stream in (proc.stdout, proc.stderr):
            try:
                if stream is not None:
                    stream.close()
            except Exception:
                pass

    def stop(code: str, message: str) -> None:
        try:
            proc.kill()
        except OSError:
            pass
        try:
            proc.wait(timeout=5)
        except Exception:
            pass
        close_pipes()
        raise WmlUpdateError(code, message, None, events)

    while True:
        if cancel is not None and cancel.is_set():
            stop("cancelled", "cancelled by caller")
        wait = 0.1
        if deadline is not None:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                stop("cancelled", f"updater timed out after {timeout}s")
            wait = min(wait, remaining)
        try:
            line = lines.get(timeout=wait)
        except queue.Empty:
            continue
        if line is None:
            break
        line = line.strip()
        if not line:
            continue
        try:
            obj = json.loads(line)
        except json.JSONDecodeError:
            continue
        if not isinstance(obj, dict):
            continue
        if on_event is not None:
            try:
                on_event(obj)
            except Exception:
                pass
        typ = obj.get("type")
        if typ == "result":
            data = obj.get("data")
            if isinstance(data, dict):
                result = data
            events.append(obj)
        elif typ == "error":
            err = obj.get("error") if isinstance(obj.get("error"), dict) else {}
            failure = (
                str(err.get("code") or "internal"),
                str(err.get("message") or "updater error"),
            )
            events.append(obj)
        elif not typ:
            result = obj
            events.append(obj)
        else:
            events.append(obj)

    code = proc.wait()
    stderr_thread.join(timeout=1.0)
    close_pipes()
    stderr = "".join(stderr_parts)
    if failure is not None or code != 0:
        if failure is None:
            failure = (
                _EXIT_CODES.get(code, "internal"),
                stderr.strip() or f"updater exited with code {code}",
            )
        raise WmlUpdateError(failure[0], failure[1], code, events)
    return Outcome(result=result, events=events, exit_code=code, argv=argv, stderr=stderr)


class Server:
    """A supervised ``wml-update serve`` process with a loopback HTTP client."""

    def __init__(
        self,
        proc: subprocess.Popen[str],
        base_url: str,
        token: str,
        stderr_parts: list[str],
        stderr_thread: threading.Thread,
    ) -> None:
        self._proc = proc
        self.base_url = base_url.rstrip("/")
        self.token = token
        self.pid = proc.pid
        self._stderr_parts = stderr_parts
        self._stderr_thread = stderr_thread
        self._closed = False

    @classmethod
    def start(
        cls,
        binary: str,
        config: str,
        *,
        env: Optional[dict[str, str]] = None,
        token: Optional[str] = None,
        startup_timeout: float = 15.0,
    ) -> "Server":
        argv = [str(binary), "--config", str(config), "--json", "serve"]
        proc_env = os.environ.copy()
        if env:
            proc_env.update(env)
        if token:
            proc_env["WML_UPDATE_TOKEN"] = token
        try:
            proc = subprocess.Popen(
                argv,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                encoding="utf-8",
                errors="replace",
                bufsize=1,
                env=proc_env,
            )
        except OSError as exc:
            raise WmlUpdateError("config", f"cannot start updater server: {exc}") from exc

        stderr_parts: list[str] = []

        def drain_stderr() -> None:
            try:
                assert proc.stderr is not None
                for line in proc.stderr:
                    stderr_parts.append(line)
            except Exception:
                pass

        stderr_thread = threading.Thread(target=drain_stderr, daemon=True)
        stderr_thread.start()

        lines: "queue.Queue[Optional[str]]" = queue.Queue()

        def read_stdout() -> None:
            try:
                assert proc.stdout is not None
                for line in proc.stdout:
                    lines.put(line)
            except Exception:
                pass
            finally:
                lines.put(None)

        threading.Thread(target=read_stdout, daemon=True).start()

        deadline = time.monotonic() + startup_timeout
        ready: Optional[dict[str, Any]] = None
        while ready is None:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                _terminate(proc)
                raise WmlUpdateError("internal", "timed out waiting for the serve ready line")
            try:
                line = lines.get(timeout=min(0.2, remaining))
            except queue.Empty:
                if proc.poll() is not None:
                    break
                continue
            if line is None:
                break
            line = line.strip()
            if not line:
                continue
            try:
                obj = json.loads(line)
            except json.JSONDecodeError:
                continue
            if isinstance(obj, dict) and obj.get("type") == "ready":
                ready = obj
                break
        if ready is None:
            _terminate(proc)
            message = "".join(stderr_parts).strip() or "server exited before becoming ready"
            raise WmlUpdateError("internal", message)
        ready_token = ready.get("token") or token or proc_env.get("WML_UPDATE_TOKEN")
        if not ready_token:
            _terminate(proc)
            raise WmlUpdateError("internal", "serve ready line did not include a generated token")
        return cls(proc, str(ready["url"]), str(ready_token), stderr_parts, stderr_thread)

    def __enter__(self) -> "Server":
        return self

    def __exit__(self, *_exc: object) -> None:
        self.close()

    def request(
        self,
        method: str,
        path: str,
        payload: Optional[dict[str, Any]] = None,
        *,
        timeout: float = 30.0,
        headers: Optional[dict[str, str]] = None,
    ) -> dict[str, Any]:
        data = None if payload is None else json.dumps(payload).encode("utf-8")
        request_headers = {"Authorization": "Bearer " + self.token}
        if headers:
            request_headers.update(headers)
        if data is not None:
            request_headers["Content-Type"] = "application/json"
        req = urllib.request.Request(
            self.base_url + path,
            data=data,
            headers=request_headers,
            method=method,
        )
        try:
            with urllib.request.urlopen(req, timeout=timeout) as resp:
                body = resp.read()
                if not body:
                    return {}
                try:
                    obj = json.loads(body.decode("utf-8"))
                except (UnicodeDecodeError, json.JSONDecodeError) as exc:
                    raise WmlUpdateError(
                        "internal", f"invalid JSON response from {path}: {exc}"
                    ) from exc
                return obj if isinstance(obj, dict) else {"data": obj}
        except urllib.error.HTTPError as exc:
            raw = exc.read()
            try:
                obj = json.loads(raw.decode("utf-8"))
            except Exception:
                obj = {}
            err = obj.get("error") if isinstance(obj, dict) and isinstance(obj.get("error"), dict) else {}
            code = str(err.get("code") or "http")
            message = str(err.get("message") or raw.decode("utf-8", "replace") or exc)
            raise WmlUpdateError(code, message, exc.code) from exc
        except (urllib.error.URLError, OSError, TimeoutError) as exc:
            raise WmlUpdateError("network", f"request failed: {exc}", None) from exc

    def health(self) -> dict[str, Any]:
        return self.request("GET", "/v1/health")

    def info(self) -> dict[str, Any]:
        return self.request("GET", "/v1/info")

    def status(self) -> dict[str, Any]:
        return self.request("GET", "/v1/status")

    def check(self, current_version: Optional[str] = None) -> dict[str, Any]:
        payload: dict[str, Any] = {}
        if current_version is not None:
            payload["current_version"] = current_version
        return self.request("POST", "/v1/check", payload)

    def update(
        self,
        current_version: Optional[str] = None,
        *,
        force: bool = False,
        defer: bool = False,
        wait_pids: Iterable[int] = (),
    ) -> dict[str, Any]:
        payload: dict[str, Any] = {"force": force, "defer": defer, "wait_pids": list(wait_pids)}
        if current_version is not None:
            payload["current_version"] = current_version
        return self.request("POST", "/v1/update", payload)

    def fetch(self, current_version: Optional[str] = None, output: Optional[str] = None) -> dict[str, Any]:
        payload: dict[str, Any] = {}
        if current_version is not None:
            payload["current_version"] = current_version
        if output is not None:
            payload["output"] = output
        return self.request("POST", "/v1/fetch", payload)

    def rollback(self) -> dict[str, Any]:
        return self.request("POST", "/v1/rollback", {})

    def mark(self, version: str, sha256: Optional[str] = None) -> dict[str, Any]:
        payload: dict[str, Any] = {"version": version}
        if sha256 is not None:
            payload["sha256"] = sha256
        return self.request("POST", "/v1/mark", payload)

    def jobs(self) -> list[dict[str, Any]]:
        obj = self.request("GET", "/v1/jobs")
        jobs = obj.get("jobs")
        return jobs if isinstance(jobs, list) else []

    def job(self, job_id: str) -> dict[str, Any]:
        return self.request("GET", f"/v1/jobs/{job_id}")

    def cancel(self, job_id: str) -> dict[str, Any]:
        return self.request("POST", f"/v1/jobs/{job_id}/cancel", {})

    def wait_job(self, job_id: str, *, timeout: float = 60.0, poll: float = 0.05) -> dict[str, Any]:
        deadline = time.monotonic() + timeout
        while True:
            snap = self.job(job_id)
            if snap.get("status") != "running":
                return snap
            if time.monotonic() >= deadline:
                raise WmlUpdateError("cancelled", f"timed out waiting for job {job_id}")
            time.sleep(poll)

    def events(
        self,
        job_id: str,
        *,
        last_event_id: Optional[str] = None,
        timeout: float = 60.0,
    ) -> Iterator[dict[str, Any]]:
        headers = {
            "Authorization": "Bearer " + self.token,
            "Accept": "text/event-stream",
        }
        if last_event_id is not None:
            headers["Last-Event-ID"] = str(last_event_id)
        req = urllib.request.Request(
            self.base_url + f"/v1/jobs/{job_id}/events", headers=headers, method="GET"
        )

        def parse_event(data_lines: list[str]) -> Optional[dict[str, Any]]:
            if not data_lines:
                return None
            try:
                obj = json.loads("\n".join(data_lines))
            except json.JSONDecodeError:
                return None
            return obj if isinstance(obj, dict) else None

        buffered: list[str] = []
        try:
            with urllib.request.urlopen(req, timeout=timeout) as resp:
                for raw in resp:
                    line = raw.decode("utf-8", "replace").rstrip("\r\n")
                    if line == "":
                        obj = parse_event(buffered)
                        buffered = []
                        if obj is not None:
                            yield obj
                        continue
                    if line.startswith(":"):
                        continue
                    if line.startswith("data:"):
                        value = line[5:]
                        if value.startswith(" "):
                            value = value[1:]
                        buffered.append(value)
                obj = parse_event(buffered)
                if obj is not None:
                    yield obj
        except urllib.error.HTTPError as exc:
            raw = exc.read()
            try:
                obj = json.loads(raw.decode("utf-8"))
            except Exception:
                obj = {}
            err = obj.get("error") if isinstance(obj, dict) and isinstance(obj.get("error"), dict) else {}
            raise WmlUpdateError(
                str(err.get("code") or "http"),
                str(err.get("message") or raw.decode("utf-8", "replace") or exc),
                exc.code,
            ) from exc
        except (urllib.error.URLError, OSError, TimeoutError) as exc:
            raise WmlUpdateError("network", f"event stream failed: {exc}", None) from exc

    def stderr(self) -> str:
        return "".join(self._stderr_parts)

    def close(self) -> None:
        if self._closed:
            return
        self._closed = True
        _terminate(self._proc)


def _terminate(proc: subprocess.Popen[str]) -> None:
    try:
        if proc.poll() is None:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait(timeout=5)
    except Exception:
        pass
    for stream in (proc.stdout, proc.stderr):
        try:
            if stream is not None:
                stream.close()
        except Exception:
            pass
