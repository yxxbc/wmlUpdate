#!/usr/bin/env python3
"""Spark Store / APTSS reference adapter for wml-update-adapter/v1.

Stdlib-only adapter for Spark Store 5.3.9's current APTSS path:

* apt -c aptss-apt.conf list --upgradable ...   (read-only discovery)
* apt download <pkg>=<version> --print-uris ... (read-only plan metadata)
* apt download <pkg>=<version> ...              (private temp download)
* pkexec /opt/spark-store/extras/shell-caller.sh ssinstall <deb> ...
  (Spark's own privileged ssinstall entry point)

It does not claim rollback, APM support, or non-SemVer Debian versions.
"""

import argparse
import datetime as dt
import hashlib
import json
import os
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
import time
import uuid

PROTOCOL = "wml-update-adapter/v1"
MAX_MESSAGE = 4096
MAX_LINE = 1 << 20

SEMVER_RE = re.compile(
    r"^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)"
    r"(?:-(0|[1-9][0-9]*|[0-9A-Za-z-]*[A-Za-z-][0-9A-Za-z-]*)"
    r"(?:\.(0|[1-9][0-9]*|[0-9A-Za-z-]*[A-Za-z-][0-9A-Za-z-]*))*)?"
    r"(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$"
)
PKG_RE = re.compile(r"^[a-z0-9][a-z0-9+.-]*$")
ID_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]*\.[A-Za-z0-9._-]+$")
LIST_RE = re.compile(
    r"^([^\s/]+)(?::[^\s/]+)?/\S+\s+(\S+)\s+(\S+)\s+"
    r"\[upgradable from:\s*([^\]]+)\]\s*$"
)
URI_RE = re.compile(r"^'([^']+)'\s+(\S+)\s+(\d+)(?:\s+SHA512:(\S+))?$")
SHA512_RE = re.compile(r"^[0-9a-fA-F]{128}$")

FAIL_MARKERS = (
    "OMG-IT-GOES-WRONG",
    "放弃安装",
    "dry-run测试仍然失败",
    "Package manager quit with exit code",
    "包管理器以错误代码退出",
)
PERMISSION_MARKERS = (
    "not authorized",
    "authentication agent",
    "incorrect password",
    "dismissed",
    "permission denied",
    "没有权限",
    "认证失败",
)
NETWORK_MARKERS = (
    "temporary failure",
    "could not resolve",
    "failed to fetch",
    "unable to fetch",
    "connection timed out",
    "network is unreachable",
    "connection refused",
)
VERIFY_MARKERS = (
    "NO_PACKAGE_FILE_FOUND",
    "校验失败",
    "验证失败",
    "hash check failed",
)


def utcnow():
    return dt.datetime.now(dt.timezone.utc)


def isoformat(ts):
    return ts.astimezone(dt.timezone.utc).isoformat(timespec="seconds").replace("+00:00", "Z")


def parse_rfc3339(value):
    if not isinstance(value, str) or not value:
        raise ValueError("missing timestamp")
    if value.endswith("Z"):
        value = value[:-1] + "+00:00"
    parsed = dt.datetime.fromisoformat(value)
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=dt.timezone.utc)
    return parsed.astimezone(dt.timezone.utc)


def truncate(value):
    if len(value) <= MAX_MESSAGE:
        return value
    return value[:MAX_MESSAGE]


def valid_semver(value):
    return isinstance(value, str) and SEMVER_RE.match(value) is not None


class AdapterError(Exception):
    def __init__(self, code, message, retryable=False, state_modified="no"):
        super().__init__(message)
        self.code = str(code)
        self.message = str(message)
        self.retryable = bool(retryable)
        if state_modified not in ("no", "yes", "unknown"):
            state_modified = "unknown"
        self.state_modified = state_modified


class Operation:
    def __init__(self, operation_id):
        self.operation_id = operation_id
        self.cancel_event = threading.Event()
        self.lock = threading.Lock()
        self.proc = None
        self.stage = "prepare"
        self.state_modified = "no"

    def set_proc(self, proc):
        with self.lock:
            self.proc = proc

    def clear_proc(self, proc):
        with self.lock:
            if self.proc is proc:
                self.proc = None

    def cancel(self):
        self.cancel_event.set()
        with self.lock:
            proc = self.proc
        if proc is not None:
            terminate_process(proc)


def terminate_process(proc):
    """Terminate a process group with SIGTERM, then SIGKILL after a short wait."""
    try:
        pgid = os.getpgid(proc.pid)
    except (ProcessLookupError, PermissionError):
        pgid = None
    if proc.poll() is None:
        if pgid is not None:
            try:
                os.killpg(pgid, signal.SIGTERM)
            except (ProcessLookupError, PermissionError):
                try:
                    proc.terminate()
                except ProcessLookupError:
                    pass
        else:
            try:
                proc.terminate()
            except ProcessLookupError:
                pass
        try:
            proc.wait(timeout=5)
            return
        except subprocess.TimeoutExpired:
            pass
    if proc.poll() is None:
        if pgid is not None:
            try:
                os.killpg(pgid, signal.SIGKILL)
            except (ProcessLookupError, PermissionError):
                try:
                    proc.kill()
                except ProcessLookupError:
                    pass
        else:
            try:
                proc.kill()
            except ProcessLookupError:
                pass
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            pass


class SparkAdapter:
    def __init__(self, args):
        self.args = args
        self.adapter_id = args.adapter_id
        self.manager_id = args.manager_id
        self.package = args.package
        self.write_lock = threading.Lock()
        self.plans_lock = threading.Lock()
        self.ops_lock = threading.Lock()
        self.plans = {}
        self.ops = {}

    # ---- protocol output ----

    def emit(self, event):
        line = json.dumps(event, ensure_ascii=False, separators=(",", ":")) + "\n"
        with self.write_lock:
            sys.stdout.write(line)
            sys.stdout.flush()

    def emit_progress(self, request_id, phase, percent):
        self.emit({
            "type": "progress", "request_id": request_id,
            "phase": phase, "percent": percent,
        })

    def emit_log(self, request_id, level, message):
        message = truncate(str(message).replace("\x00", ""))
        if not message:
            return
        self.emit({
            "type": "log", "request_id": request_id,
            "level": level, "message": message,
        })

    def emit_log_block(self, request_id, stdout, stderr, limit=20):
        lines = []
        for stream in (stdout, stderr):
            if not stream:
                continue
            for raw in stream.splitlines():
                line = raw.strip()
                if line:
                    lines.append(line)
        for line in lines[-limit:]:
            self.emit_log(request_id, "info", line)

    def emit_warning(self, request_id, message):
        self.emit({"type": "warning", "request_id": request_id, "message": truncate(message)})

    def send_result(self, request_id, data):
        self.emit({"type": "result", "request_id": request_id, "data": data})

    def send_error(self, request_id, err):
        self.emit({
            "type": "error", "request_id": request_id,
            "error": {
                "code": err.code, "message": truncate(err.message),
                "retryable": err.retryable, "state_modified": err.state_modified,
            },
        })

    # ---- command execution ----

    def apt_env(self):
        env = os.environ.copy()
        env["LANGUAGE"] = "en_US"
        return env

    @staticmethod
    def command_environment(env):
        base = {}
        for key in ("PATH", "HOME", "USER", "LOGNAME", "LANGUAGE", "LANG", "LC_ALL", "TMPDIR", "TMP", "TEMP"):
            if key in (env or os.environ):
                base[key] = (env or os.environ)[key]
        return base

    def run_command(self, argv, timeout, cwd=None, env=None, op=None):
        if op is not None and op.cancel_event.is_set():
            return -1, "", "", True, False
        try:
            proc = subprocess.Popen(
                argv,
                stdin=subprocess.DEVNULL,
                stdout=subprocess.PIPE,
                stderr=subprocess.PIPE,
                text=True,
                encoding="utf-8",
                errors="replace",
                cwd=cwd,
                env=env,
                start_new_session=True,
            )
        except FileNotFoundError as exc:
            raise AdapterError("command_unavailable", "required command not found: %s" % (argv[0],)) from exc
        except OSError as exc:
            raise AdapterError("command_unavailable", "cannot start %s: %s" % (argv[0], exc)) from exc
        if op is not None:
            op.set_proc(proc)
        out = ""
        err = ""
        cancelled = False
        timed_out = False
        deadline = time.monotonic() + timeout
        try:
            while True:
                if op is not None and op.cancel_event.is_set():
                    cancelled = True
                    terminate_process(proc)
                    break
                if time.monotonic() > deadline:
                    timed_out = True
                    terminate_process(proc)
                    break
                try:
                    out, err = proc.communicate(timeout=0.2)
                    break
                except subprocess.TimeoutExpired:
                    continue
            if cancelled or timed_out:
                try:
                    out, err = proc.communicate(timeout=1)
                except subprocess.TimeoutExpired:
                    terminate_process(proc)
            return proc.returncode, out or "", err or "", cancelled, timed_out
        finally:
            if op is not None:
                op.clear_proc(proc)

    def raise_command_error(self, rc, out, err, *, retryable=True, state_modified="no"):
        combined = (out or "") + "\n" + (err or "")
        low = combined.lower()
        if any(m in low for m in PERMISSION_MARKERS):
            raise AdapterError("permission_denied", "Spark/APTSS permission or elevation failed", False, state_modified)
        if any(m in low for m in NETWORK_MARKERS):
            raise AdapterError("network_error", "Spark repository/network request failed", True, state_modified)
        raise AdapterError("apt_failed", "apt command failed (rc=%s): %s" % (rc, truncate(combined.strip())), retryable, state_modified)

    # ---- discovery / package state ----

    def query_upgradable(self):
        argv = [self.args.apt_bin, "-c", self.args.apt_config, "list", "--upgradable",
                "-o", "Dir::Etc::sourcelist=" + self.args.sourcelist,
                "-o", "Dir::Etc::sourceparts=/dev/null",
                "-o", "APT::Get::List-Cleanup=0"]
        rc, out, err, cancelled, timed_out = self.run_command(
            argv, self.args.discover_timeout, env=self.apt_env())
        if cancelled:
            raise AdapterError("cancelled", "discover cancelled", False, "no")
        if timed_out:
            raise AdapterError("discover_timeout", "apt list timed out", True, "no")
        if rc != 0:
            self.raise_command_error(rc, out, err, retryable=True)
        for line in out.splitlines():
            line = line.strip()
            match = LIST_RE.match(line)
            if not match:
                continue
            name = match.group(1)
            if name != self.package:
                continue
            available = match.group(2)
            current = match.group(4).strip()
            return current, available
        return None

    def query_installed(self):
        fmt = "${Version}\\t${Status}\\n"
        rc, out, err, cancelled, timed_out = self.run_command(
            [self.args.dpkg_query, "-W", "-f=" + fmt, self.package],
            self.args.discover_timeout, env=self.apt_env())
        if cancelled:
            raise AdapterError("cancelled", "query cancelled", False, "no")
        if timed_out:
            raise AdapterError("query_timeout", "dpkg-query timed out", True, "no")
        if rc != 0:
            return None, None
        line = out.strip().splitlines()[0] if out.strip() else ""
        parts = line.split("\t")
        if len(parts) < 2:
            return parts[0] if parts else None, ""
        return parts[0], parts[1]

    def read_plan_uri(self, version):
        argv = [
            self.args.apt_bin, "download", "%s=%s" % (self.package, version), "--print-uris",
            "-c", self.args.apt_config,
            "-o", "Dir::Etc::sourcelist=" + self.args.sourcelist,
            "-o", "Dir::Etc::sourceparts=/dev/null",
        ]
        rc, out, err, cancelled, timed_out = self.run_command(
            argv, self.args.discover_timeout, env=self.apt_env())
        if cancelled:
            raise AdapterError("cancelled", "plan cancelled", False, "no")
        if timed_out:
            raise AdapterError("plan_timeout", "apt download --print-uris timed out", True, "no")
        if rc != 0:
            self.raise_command_error(rc, out, err, retryable=True)
        for line in out.splitlines():
            match = URI_RE.match(line.strip())
            if not match:
                continue
            url, filename, size, sha512 = match.group(1), match.group(2), int(match.group(3)), match.group(4)
            if not (url.startswith("https://") or url.startswith("http://")):
                raise AdapterError("plan_invalid", "unsupported package URL scheme", False, "no")
            if filename != os.path.basename(filename) or filename in ("", ".", "..") or "\x00" in filename:
                raise AdapterError("plan_invalid", "unsafe package filename from apt", False, "no")
            if size <= 0:
                raise AdapterError("plan_invalid", "invalid package size from apt", False, "no")
            if not sha512 or not SHA512_RE.match(sha512):
                raise AdapterError("integrity_unavailable", "Spark index has no SHA512 for this package", False, "no")
            return {"url": url, "filename": filename, "size": size, "sha512": sha512.lower()}
        raise AdapterError("plan_invalid", "apt --print-uris returned no package URI", False, "no")

    # ---- operations ----

    def descriptor(self):
        return {
            "protocol": PROTOCOL,
            "id": self.adapter_id,
            "name": "Spark Store APTSS",
            "version": "1.0.0",
            "manager_ids": [self.manager_id],
            "capabilities": {
                "discover": True,
                "plan": True,
                "apply": True,
                "progress": True,
                "status": False,
                "cancel": True,
                "rollback": False,
                "batch": False,
                "scoped_update": True,
            },
        }

    def handle_discover(self, request_id, input_obj):
        if "targets" in input_obj and not isinstance(input_obj["targets"], list):
            raise AdapterError("invalid_request", "discover.targets must be an array")
        channel = str(input_obj.get("channel") or "stable").strip().lower()
        if channel and channel != "stable":
            raise AdapterError("unsupported_channel", "Spark Store APTSS currently exposes only the stable channel")
        state = self.query_upgradable()
        if state is None:
            return {"candidates": []}
        current, available = state
        if not valid_semver(current) or not valid_semver(available):
            raise AdapterError(
                "unsupported_version",
                "WUAP v1 requires SemVer; Debian version pair %r -> %r is not representable" % (current, available),
                False, "no",
            )
        candidate = {
            "target_id": self.package,
            "name": self.package,
            "current_version": current,
            "available_version": available,
            "channel": "stable",
            "manager_id": self.manager_id,
            "summary": "Spark Store package %s %s -> %s" % (self.package, current, available),
            "native_reference": {"package": self.package, "manager": self.manager_id},
        }
        return {"candidates": [candidate]}

    def handle_plan(self, request_id, input_obj):
        target_id = str(input_obj.get("target_id") or "")
        candidate = input_obj.get("candidate")
        if not isinstance(candidate, dict):
            raise AdapterError("plan_invalid", "plan input is missing candidate")
        if target_id != self.package:
            raise AdapterError("plan_invalid", "target_id %r does not match configured package %r" % (target_id, self.package))
        current = candidate.get("current_version")
        available = candidate.get("available_version")
        if not valid_semver(current) or not valid_semver(available):
            raise AdapterError("unsupported_version", "candidate versions must be strict SemVer", False, "no")
        if str(candidate.get("manager_id") or "") != self.manager_id:
            raise AdapterError("plan_invalid", "candidate manager_id does not match", False, "no")
        state = self.query_upgradable()
        if state is None:
            raise AdapterError("plan_invalid", "package is no longer upgradable in the Spark repository", False, "no")
        latest_current, latest_available = state
        if latest_current != current or latest_available != available:
            raise AdapterError("plan_invalid", "available package changed since discover; run Check again", False, "no")
        uri = self.read_plan_uri(available)
        now = utcnow()
        expires = now + dt.timedelta(seconds=self.args.plan_ttl)
        plan_id = "spark-" + uuid.uuid4().hex[:20]
        plan = {
            "plan_id": plan_id,
            "expires_at": isoformat(expires),
            "targets": [{
                "target_id": self.package,
                "package_id": self.package,
                "current_version": current,
                "available_version": available,
            }],
            "changes": [{
                "package_id": self.package,
                "action": "upgrade",
                "from": current,
                "to": available,
            }],
            "download_size": uri["size"],
            "requires_privilege": True,
            "warnings": [
                "Applies through Spark Store's pkexec shell-caller and ssinstall; APTSS has no rollback",
            ],
        }
        record = {
            "plan": plan,
            "package": self.package,
            "current": current,
            "available": available,
            "uri": uri,
            "expires": expires,
            "consumed": False,
        }
        with self.plans_lock:
            self.plans[plan_id] = record
        return plan

    def validate_apply_plan(self, input_obj):
        plan = input_obj.get("plan")
        if not isinstance(plan, dict):
            raise AdapterError("plan_invalid", "apply input is missing plan")
        plan_id = plan.get("plan_id")
        if not isinstance(plan_id, str) or not plan_id:
            raise AdapterError("plan_invalid", "plan_id is required")
        with self.plans_lock:
            record = self.plans.get(plan_id)
            if record is None:
                raise AdapterError("plan_invalid", "apply did not reference a plan issued by this adapter")
            if record["consumed"]:
                raise AdapterError("plan_consumed", "plan was already consumed", False, "no")
            now = utcnow()
            if now >= record["expires"]:
                raise AdapterError("plan_expired", "plan has expired; run Check again", False, "no")
            targets = plan.get("targets")
            changes = plan.get("changes")
            if not isinstance(targets, list) or len(targets) != 1 or not isinstance(changes, list):
                raise AdapterError("plan_invalid", "plan scope does not match")
            target = targets[0]
            if not isinstance(target, dict):
                raise AdapterError("plan_invalid", "plan target is invalid")
            if (target.get("target_id") != record["package"] or
                    target.get("package_id") != record["package"] or
                    target.get("current_version") != record["current"] or
                    target.get("available_version") != record["available"]):
                raise AdapterError("plan_invalid", "plan target does not match the issued plan")
            expected_change = {
                "package_id": record["package"], "action": "upgrade",
                "from": record["current"], "to": record["available"],
            }
            if not any(isinstance(ch, dict) and all(ch.get(k) == v for k, v in expected_change.items())
                       for ch in changes):
                raise AdapterError("plan_invalid", "plan changes do not match the issued plan")
            expected_size = plan.get("download_size")
            if expected_size != record["uri"]["size"]:
                raise AdapterError("plan_invalid", "plan download_size does not match the issued plan")
            record["consumed"] = True
            return record

    def handle_apply(self, request_id, input_obj):
        operation_id = str(input_obj.get("operation_id") or "")
        if not operation_id:
            raise AdapterError("invalid_request", "operation_id is required")
        record = self.validate_apply_plan(input_obj)
        op = Operation(operation_id)
        with self.ops_lock:
            if operation_id in self.ops:
                raise AdapterError("duplicate_operation", "operation_id is already running", False, "no")
            self.ops[operation_id] = op
        tmpdir = None
        try:
            installed_version, installed_status = self.query_installed()
            if installed_version == record["available"] and "install ok installed" in (installed_status or ""):
                return {
                    "status": "up_to_date", "operation_id": operation_id,
                    "target_id": self.package, "package_id": self.package,
                    "version": record["available"], "warnings": [], "state_modified": "no",
                }
            if installed_version != record["current"] or "install ok installed" not in (installed_status or ""):
                raise AdapterError(
                    "plan_invalid",
                    "installed package version changed since check (%r, %r)" % (installed_version, installed_status),
                    False, "no",
                )

            op.stage = "download"
            op.state_modified = "no"
            self.emit_progress(request_id, "download", 0)
            tmpdir = tempfile.mkdtemp(prefix="wml-spark-")
            os.chmod(tmpdir, 0o700)
            argv = [
                self.args.apt_bin, "download", "%s=%s" % (self.package, record["available"]),
                "-c", self.args.apt_config,
                "-o", "Dir::Etc::sourcelist=" + self.args.sourcelist,
                "-o", "Dir::Etc::sourceparts=/dev/null",
            ]
            rc, out, err, cancelled, timed_out = self.run_command(
                argv, self.args.download_timeout, cwd=tmpdir, env=self.apt_env(), op=op)
            self.emit_log_block(request_id, out, err)
            if cancelled:
                raise AdapterError("cancelled", "download cancelled", False, "no")
            if timed_out:
                raise AdapterError("command_timeout", "apt download timed out", True, "no")
            if rc != 0:
                self.raise_command_error(rc, out, err, retryable=True, state_modified="no")
            deb_path = os.path.join(tmpdir, record["uri"]["filename"])
            if not os.path.isfile(deb_path):
                raise AdapterError("integrity_failed", "apt download did not produce the expected package file", False, "no")
            if os.path.getsize(deb_path) != record["uri"]["size"]:
                raise AdapterError("integrity_failed", "downloaded package size does not match the Spark index", False, "no")
            digest = sha512_file(deb_path)
            if digest != record["uri"]["sha512"]:
                raise AdapterError("integrity_failed", "downloaded package SHA512 does not match the Spark index", False, "no")
            self.emit_progress(request_id, "download", 100)
            self.emit_progress(request_id, "verify", 100)

            if op.cancel_event.is_set():
                raise AdapterError("cancelled", "apply cancelled before install", False, "no")
            op.stage = "install"
            # ssinstall/APTSS has no rollback; a failure or cancellation from
            # here on may leave dpkg/APT in an unknown state.
            op.state_modified = "unknown"
            self.emit_progress(request_id, "install", 0)
            argv = [
                self.args.pkexec_bin, self.args.shell_caller,
                "ssinstall", deb_path,
                "--delete-after-install", "--no-create-desktop-entry",
            ]
            rc, out, err, cancelled, timed_out = self.run_command(
                argv, self.args.apply_timeout, env=self.command_environment(self.apt_env()), op=op)
            self.emit_log_block(request_id, out, err, limit=40)
            combined = (out or "") + "\n" + (err or "")
            low = combined.lower()
            if cancelled:
                raise AdapterError("cancelled", "install cancelled; package state may be partially modified", False, "unknown")
            if timed_out:
                raise AdapterError("command_timeout", "ssinstall timed out; package state may be partially modified", True, "unknown")
            if any(m in low for m in PERMISSION_MARKERS) and not any(m in combined for m in FAIL_MARKERS):
                raise AdapterError("permission_denied", "pkexec/Spark elevation failed", False, "no")
            if any(m in combined for m in FAIL_MARKERS) or rc != 0:
                if any(m in combined for m in ("放弃安装", "dry-run测试仍然失败")):
                    raise AdapterError("dependency_conflict", "ssinstall dry-run rejected the package", False, "no")
                if any(m in combined for m in VERIFY_MARKERS):
                    raise AdapterError("integrity_failed", "ssinstall package verification failed", False, "no")
                if rc == 127 or any(m in low for m in PERMISSION_MARKERS):
                    raise AdapterError("permission_denied", "pkexec/Spark elevation failed", False, "no")
                raise AdapterError(
                    "install_failed",
                    "ssinstall failed (rc=%s); package state may be partially modified: %s" % (rc, truncate(combined.strip())),
                    False, "unknown",
                )
            new_version, new_status = self.query_installed()
            if new_version != record["available"] or "install ok installed" not in (new_status or ""):
                raise AdapterError(
                    "install_failed",
                    "ssinstall reported success but dpkg shows %r (%r)" % (new_version, new_status),
                    False, "unknown",
                )
            self.emit_progress(request_id, "install", 100)
            return {
                "status": "updated",
                "operation_id": operation_id,
                "target_id": self.package,
                "package_id": self.package,
                "previous_version": record["current"],
                "version": record["available"],
                "warnings": [],
                "state_modified": "yes",
            }
        finally:
            if tmpdir:
                shutil.rmtree(tmpdir, ignore_errors=True)
            with self.ops_lock:
                if self.ops.get(operation_id) is op:
                    del self.ops[operation_id]

    def handle_cancel(self, input_obj):
        operation_id = str(input_obj.get("operation_id") or "")
        if not operation_id:
            raise AdapterError("invalid_request", "operation_id is required")
        with self.ops_lock:
            op = self.ops.get(operation_id)
        if op is None:
            return {"operation_id": operation_id, "accepted": False}
        op.cancel()
        return {"operation_id": operation_id, "accepted": True}

    def dispatch(self, request_id, operation, input_obj):
        if operation == "describe":
            return self.descriptor()
        if operation == "discover":
            return self.handle_discover(request_id, input_obj)
        if operation == "plan":
            return self.handle_plan(request_id, input_obj)
        if operation == "apply":
            return self.handle_apply(request_id, input_obj)
        if operation == "cancel":
            return self.handle_cancel(input_obj)
        if operation == "status":
            raise AdapterError("unsupported", "status is not implemented by the Spark APTSS adapter", False, "no")
        if operation == "rollback":
            raise AdapterError("unsupported", "APTSS has no rollback operation", False, "no")
        if operation == "refresh":
            raise AdapterError("unsupported", "refresh is not triggered implicitly; use Spark's own source refresh", False, "no")
        raise AdapterError("unsupported", "unknown operation %r" % (operation,), False, "no")

    def handle_request(self, req):
        request_id = req.get("request_id")
        try:
            if req.get("protocol") != PROTOCOL:
                raise AdapterError("protocol_mismatch", "unsupported adapter protocol version")
            operation = req.get("operation")
            if not isinstance(operation, str) or not operation:
                raise AdapterError("invalid_request", "operation is required")
            input_obj = req.get("input")
            if input_obj is None:
                input_obj = {}
            if not isinstance(input_obj, dict):
                raise AdapterError("invalid_request", "input must be an object")
            data = self.dispatch(request_id, operation, input_obj)
            self.send_result(request_id, data)
        except AdapterError as exc:
            self.send_error(request_id, exc)
        except Exception as exc:  # keep protocol intact on unexpected bugs
            sys.stderr.write("spark adapter internal error: %r\n" % (exc,))
            self.send_error(request_id, AdapterError("internal_error", "internal adapter error"))


def sha512_file(path):
    digest = hashlib.sha512()
    with open(path, "rb") as handle:
        while True:
            chunk = handle.read(1024 * 1024)
            if not chunk:
                break
            digest.update(chunk)
    return digest.hexdigest()


def parse_args(argv):
    parser = argparse.ArgumentParser(description="WML Update Spark Store/APTSS adapter (WUAP v1)")
    parser.add_argument("--id", dest="adapter_id", default="org.wml.spark-aptss")
    parser.add_argument("--manager-id", default="spark.aptss")
    parser.add_argument("--package", required=True, help="Debian package name to manage")
    parser.add_argument("--apt-bin", default="/usr/bin/apt")
    parser.add_argument("--apt-config", default="/opt/durapps/spark-store/bin/apt-fast-conf/aptss-apt.conf")
    parser.add_argument("--sourcelist", default="/opt/durapps/spark-store/bin/apt-fast-conf/sources.list.d/aptss.list")
    parser.add_argument("--pkexec-bin", default="/usr/bin/pkexec")
    parser.add_argument("--shell-caller", default="/opt/spark-store/extras/shell-caller.sh")
    parser.add_argument("--dpkg-query", default="/usr/bin/dpkg-query")
    parser.add_argument("--plan-ttl", type=int, default=300)
    parser.add_argument("--discover-timeout", type=int, default=30)
    parser.add_argument("--download-timeout", type=int, default=600)
    parser.add_argument("--apply-timeout", type=int, default=1800)
    args = parser.parse_args(argv)
    if not ID_RE.match(args.adapter_id) or len(args.adapter_id) > 128:
        parser.error("--id must be a namespaced adapter id")
    if not re.match(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$", args.manager_id):
        parser.error("--manager-id is invalid")
    if not PKG_RE.match(args.package):
        parser.error("--package must be a Debian package name")
    for name in ("apt_bin", "apt_config", "sourcelist", "pkexec_bin", "shell_caller", "dpkg_query"):
        value = getattr(args, name)
        if not isinstance(value, str) or not os.path.isabs(value):
            parser.error("--%s must be an absolute path" % name.replace("_", "-"))
    for name in ("plan_ttl", "discover_timeout", "download_timeout", "apply_timeout"):
        if getattr(args, name) <= 0:
            parser.error("--%s must be positive" % name.replace("_", "-"))
    return args


def main(argv=None):
    args = parse_args(sys.argv[1:] if argv is None else argv)
    adapter = SparkAdapter(args)
    threads = []
    stdin = sys.stdin.buffer
    while True:
        raw = stdin.readline(MAX_LINE + 1)
        if not raw:
            break
        if len(raw) > MAX_LINE:
            sys.stderr.write("spark adapter: oversized request line ignored\n")
            continue
        text = raw.decode("utf-8", "replace").strip()
        if not text:
            continue
        try:
            req = json.loads(text)
        except Exception:
            sys.stderr.write("spark adapter: invalid JSON request ignored\n")
            continue
        if not isinstance(req, dict):
            sys.stderr.write("spark adapter: non-object request ignored\n")
            continue
        request_id = req.get("request_id")
        if not isinstance(request_id, str) or not request_id or len(request_id) > 128:
            sys.stderr.write("spark adapter: request without valid request_id ignored\n")
            continue
        thread = threading.Thread(target=adapter.handle_request, args=(req,), daemon=False)
        thread.start()
        threads.append(thread)
        threads = [t for t in threads if t.is_alive()]
    # stdin closed: wait briefly for in-flight requests to finish or be cancelled.
    deadline = time.monotonic() + 2.0
    for thread in threads:
        remaining = max(0.0, deadline - time.monotonic())
        thread.join(timeout=remaining)
    return 0


if __name__ == "__main__":
    sys.exit(main())
