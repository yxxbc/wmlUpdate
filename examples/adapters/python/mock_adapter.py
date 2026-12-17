#!/usr/bin/env python3
"""Zero-dependency Python mock adapter for the wml-update-adapter/v1 protocol.

It reads one JSON request per stdin line, writes NDJSON events to stdout and is
driven by the same scenario JSON contract as cmd/wml-adapter-mock:

    python3 examples/adapters/python/mock_adapter.py --scenario PATH
    WML_ADAPTER_SCENARIO=PATH python3 examples/adapters/python/mock_adapter.py

Only the Python standard library is used. Requests are handled concurrently so
cancel/status can be exercised while apply is running.
"""
import argparse
import datetime
import json
import os
import sys
import threading
import time

PROTOCOL_V1 = "wml-update-adapter/v1"
DEFAULT_SCENARIO = {
    "schema_version": 1,
    "descriptor": {
        "protocol": PROTOCOL_V1,
        "id": "org.example.mock",
        "name": "WML Mock Adapter",
        "version": "1.0.0",
        "manager_ids": ["mock.manager"],
        "capabilities": {
            "discover": True,
            "plan": True,
            "apply": True,
            "progress": True,
            "status": True,
            "cancel": True,
            "rollback": False,
            "batch": False,
            "scoped_update": True,
        },
    },
    "discover": {"candidates": []},
    "plan": {"expires_in_ms": 300000},
    "apply": {"status": "updated", "state_modified": "yes"},
}


def default_candidate():
    return {
        "target_id": "com.example.app",
        "name": "Example App",
        "current_version": "1.0.0",
        "available_version": "2.0.0",
        "channel": "stable",
        "manager_id": "mock.manager",
        "summary": "Mock update",
    }


def now_utc():
    return datetime.datetime.now(datetime.timezone.utc)


def format_rfc3339(dt):
    return dt.astimezone(datetime.timezone.utc).isoformat(timespec="milliseconds").replace("+00:00", "Z")


def parse_rfc3339(value):
    if not isinstance(value, str) or not value:
        return None
    text = value[:-1] + "+00:00" if value.endswith("Z") else value
    try:
        dt = datetime.datetime.fromisoformat(text)
    except ValueError:
        return None
    if dt.tzinfo is None:
        dt = dt.replace(tzinfo=datetime.timezone.utc)
    return dt.astimezone(datetime.timezone.utc)


def substitute(value, values):
    if isinstance(value, str):
        for key, replacement in values.items():
            value = value.replace("{{" + key + "}}", str(replacement))
        return value
    if isinstance(value, list):
        return [substitute(item, values) for item in value]
    if isinstance(value, dict):
        return {k: substitute(v, values) for k, v in value.items()}
    return value


def string_field(mapping, key, fallback=""):
    if isinstance(mapping, dict):
        value = mapping.get(key)
        if isinstance(value, str) and value:
            return value
    return fallback


class MockServer:
    def __init__(self, scenario, record_handle=None):
        self.scenario = scenario
        self.record = record_handle
        self.lock = threading.RLock()
        self.cancel_lock = threading.Lock()
        self.descriptor = scenario.get("descriptor") or DEFAULT_SCENARIO["descriptor"]
        caps = self.descriptor.get("capabilities") if isinstance(self.descriptor, dict) else None
        self.capabilities = {k: bool(v) for k, v in caps.items()} if isinstance(caps, dict) else {}
        self.plans = {}
        self.ops = {}
        self.plan_seq = 0
        self.rollback_seq = 0
        self.last_candidate = None

    def write_raw(self, raw):
        with self.lock:
            sys.stdout.write(raw)
            if not raw.endswith("\n"):
                sys.stdout.write("\n")
            sys.stdout.flush()

    def write_value(self, value):
        self.write_raw(json.dumps(value, ensure_ascii=False, separators=(",", ":")))

    def flush(self):
        with self.lock:
            sys.stdout.flush()

    def record_line(self, entry):
        if self.record is None:
            return
        line = json.dumps(entry, ensure_ascii=False, separators=(",", ":")) + "\n"
        with self.lock:
            self.record.write(line)
            self.record.flush()

    def record_request(self, req):
        self.record_line({
            "event": "request",
            "time": format_rfc3339(now_utc()),
            "request_id": req.get("request_id", ""),
            "operation": req.get("operation", ""),
            "input": req.get("input"),
        })

    def record_terminal(self, req, event_type, err_obj=None):
        entry = {
            "event": "terminal",
            "time": format_rfc3339(now_utc()),
            "request_id": req.get("request_id", ""),
            "operation": req.get("operation", ""),
            "type": event_type,
        }
        if err_obj is not None:
            entry["error"] = err_obj
        self.record_line(entry)

    def emit_event(self, req, event, default_type):
        if not isinstance(event, dict):
            return
        obj = dict(event)
        if "type" not in obj and default_type:
            obj["type"] = default_type
        obj["request_id"] = req.get("request_id", "")
        self.write_value(obj)

    def emit_behavior_events(self, req, behavior, extra=None):
        for event in extra or []:
            self.emit_event(req, event, "progress")
        for event in behavior.get("events") or []:
            self.emit_event(req, event, "")

    def emit_error(self, req, err_obj):
        obj = dict(err_obj) if isinstance(err_obj, dict) else {}
        obj.setdefault("code", "mock_error")
        obj.setdefault("message", "mock adapter error")
        obj.setdefault("retryable", False)
        obj.setdefault("state_modified", "no")
        self.write_value({
            "type": "error",
            "request_id": req.get("request_id", ""),
            "error": obj,
        })
        self.record_terminal(req, "error", obj)

    def emit_configured_error(self, req, behavior):
        err = behavior.get("error")
        if err is None:
            return False
        self.emit_error(req, err)
        return True

    def emit_result(self, req, data):
        self.write_value({
            "type": "result",
            "request_id": req.get("request_id", ""),
            "data": data,
        })
        self.record_terminal(req, "result")

    def write_after_terminal(self, req, behavior):
        if behavior.get("extra_terminal"):
            self.write_value({
                "type": "result",
                "request_id": req.get("request_id", ""),
                "data": {},
            })
        for event in behavior.get("after_terminal") or []:
            if not isinstance(event, dict):
                continue
            obj = dict(event)
            obj.setdefault("request_id", req.get("request_id", ""))
            self.write_value(obj)

    def finish_special(self, req, behavior):
        oversized = behavior.get("oversized_line_bytes") or 0
        if oversized:
            request_id = json.dumps(req.get("request_id", ""))
            prefix = '{"type":"log","request_id":' + request_id + ',"level":"info","message":"'
            suffix = '"}'
            padding = max(0, int(oversized) - len(prefix) - len(suffix))
            self.write_raw(prefix + ("x" * padding) + suffix)
            return True
        if behavior.get("invalid_json"):
            self.write_raw('{"type":"result","request_id":')
            return True
        exit_code = behavior.get("exit_code")
        if exit_code is not None:
            self.flush()
            if self.record is not None:
                self.record.flush()
            os._exit(int(exit_code))
        return False

    def wait_behavior(self, behavior, cancel_event=None, ignore_cancel=False):
        delay_ms = behavior.get("delay_ms") or 0
        if delay_ms > 0:
            seconds = delay_ms / 1000.0
            if cancel_event is not None and not ignore_cancel:
                if cancel_event.wait(seconds):
                    return True
            else:
                time.sleep(seconds)
        if behavior.get("hang"):
            if cancel_event is None or ignore_cancel:
                threading.Event().wait()
            cancel_event.wait()
            return True
        if cancel_event is not None and not ignore_cancel and cancel_event.is_set():
            return True
        return False

    def op_config(self, name):
        value = self.scenario.get(name)
        return value if isinstance(value, dict) else {}

    def handle_describe(self, req):
        behavior = self.op_config("describe")
        self.emit_behavior_events(req, behavior)
        if self.wait_behavior(behavior):
            return
        if self.finish_special(req, behavior):
            return
        if self.emit_configured_error(req, behavior):
            return
        self.emit_result(req, self.descriptor)
        self.write_after_terminal(req, behavior)

    def handle_discover(self, req):
        behavior = self.op_config("discover")
        self.emit_behavior_events(req, behavior)
        if self.wait_behavior(behavior):
            return
        if self.finish_special(req, behavior):
            return
        if self.emit_configured_error(req, behavior):
            return
        cfg = self.scenario.get("discover") if isinstance(self.scenario.get("discover"), dict) else {}
        if "candidates" in cfg and cfg["candidates"] is not None:
            candidates = cfg["candidates"]
        else:
            candidates = [default_candidate()]
        if isinstance(candidates, list):
            for item in candidates:
                if isinstance(item, dict):
                    with self.lock:
                        self.last_candidate = item
                    break
        self.emit_result(req, {"candidates": candidates})
        self.write_after_terminal(req, behavior)

    def candidate_from_plan_input(self, input_value):
        if isinstance(input_value, dict):
            candidate = input_value.get("candidate")
            if isinstance(candidate, dict):
                return candidate
        with self.lock:
            last = self.last_candidate
        return last if isinstance(last, dict) else default_candidate()

    def handle_plan(self, req):
        behavior = self.op_config("plan")
        self.emit_behavior_events(req, behavior)
        if self.wait_behavior(behavior):
            return
        if self.finish_special(req, behavior):
            return
        if self.emit_configured_error(req, behavior):
            return
        cfg = self.op_config("plan")
        candidate = self.candidate_from_plan_input(req.get("input"))
        target_id = string_field(candidate, "target_id", "com.example.app")
        package_id = string_field(candidate, "package_id", target_id)
        current = string_field(candidate, "current_version", "1.0.0")
        available = string_field(candidate, "available_version", "2.0.0")
        channel = string_field(candidate, "channel", "stable")
        manager_id = string_field(candidate, "manager_id", "mock.manager")

        template = cfg.get("template")
        if isinstance(template, dict):
            plan = dict(template)
        else:
            plan = {
                "targets": [{
                    "target_id": target_id,
                    "package_id": package_id,
                    "current_version": current,
                    "available_version": available,
                }],
                "changes": [{
                    "package_id": package_id,
                    "action": "upgrade",
                    "from": current,
                    "to": available,
                }],
                "download_size": 0,
                "requires_privilege": False,
                "warnings": [],
            }
        if cfg.get("targets") is not None:
            plan["targets"] = cfg["targets"]
        if cfg.get("changes") is not None:
            plan["changes"] = cfg["changes"]
        if cfg.get("download_size") is not None:
            plan["download_size"] = cfg["download_size"]
        if cfg.get("requires_privilege") is not None:
            plan["requires_privilege"] = cfg["requires_privilege"]
        if cfg.get("warnings") is not None:
            plan["warnings"] = cfg["warnings"]

        with self.lock:
            if cfg.get("plan_id") is not None:
                plan["plan_id"] = cfg["plan_id"]
            elif "plan_id" not in plan:
                self.plan_seq += 1
                plan["plan_id"] = "plan-%d" % self.plan_seq
            if cfg.get("expires_at") is not None:
                plan["expires_at"] = cfg["expires_at"]
            elif "expires_at" not in plan:
                ms = cfg.get("expires_in_ms")
                if ms is None:
                    ms = 300000
                plan["expires_at"] = format_rfc3339(
                    now_utc() + datetime.timedelta(milliseconds=int(ms))
                )

        values = {
            "target_id": target_id,
            "package_id": package_id,
            "current_version": current,
            "available_version": available,
            "channel": channel,
            "manager_id": manager_id,
            "plan_id": string_field(plan, "plan_id", ""),
            "expires_at": string_field(plan, "expires_at", ""),
        }
        plan = substitute(plan, values)
        if "plan_id" not in plan:
            with self.lock:
                self.plan_seq += 1
                plan["plan_id"] = "plan-%d" % self.plan_seq
        if "expires_at" not in plan:
            ms = cfg.get("expires_in_ms")
            if ms is None:
                ms = 300000
            plan["expires_at"] = format_rfc3339(
                now_utc() + datetime.timedelta(milliseconds=int(ms))
            )
        normalized = json.loads(json.dumps(plan))
        plan_id = string_field(normalized, "plan_id", "")
        expiry = parse_rfc3339(normalized.get("expires_at"))
        with self.lock:
            self.plans[plan_id] = {
                "value": normalized,
                "expires_at": expiry,
                "candidate": candidate,
            }
        self.emit_result(req, normalized)
        self.write_after_terminal(req, behavior)

    def handle_apply(self, req):
        input_value = req.get("input")
        if not isinstance(input_value, dict):
            input_value = {}
        operation_id = input_value.get("operation_id") or "op-unknown"
        submitted = input_value.get("plan")
        plan_id = string_field(submitted, "plan_id", "")
        with self.lock:
            stored = self.plans.get(plan_id)
        if stored is None:
            self.emit_error(req, {
                "code": "plan_invalid",
                "message": "apply did not reference a plan issued by this adapter",
                "retryable": False,
                "state_modified": "no",
            })
            return
        if submitted != stored["value"]:
            self.emit_error(req, {
                "code": "plan_invalid",
                "message": "apply plan does not match the issued plan",
                "retryable": False,
                "state_modified": "no",
            })
            return
        expiry = stored["expires_at"]
        if expiry is not None and now_utc() >= expiry:
            self.emit_error(req, {
                "code": "plan_expired",
                "message": "the update plan has expired",
                "retryable": False,
                "state_modified": "no",
            })
            return
        cfg = self.op_config("apply")
        ignore_cancel = bool(cfg.get("ignore_cancel"))
        op = {
            "id": operation_id,
            "status": "running",
            "error": None,
            "cancel_event": threading.Event(),
            "ignore_cancel": ignore_cancel,
        }
        with self.lock:
            self.ops[operation_id] = op

        progress = list(cfg.get("progress_steps") or [])
        self.emit_behavior_events(req, cfg, progress)
        cancelled = self.wait_behavior(cfg, op["cancel_event"], ignore_cancel)
        if cancelled:
            err_obj = {
                "code": "cancelled",
                "message": "operation cancelled",
                "retryable": False,
                "state_modified": "no",
            }
            with self.lock:
                op["status"] = "cancelled"
                op["error"] = err_obj
            self.emit_error(req, err_obj)
            self.write_after_terminal(req, cfg)
            return
        if self.finish_special(req, cfg):
            with self.lock:
                op["status"] = "failed"
                op["error"] = {"code": "adapter_protocol", "message": "protocol failure"}
            return
        err = cfg.get("error")
        if err is not None:
            with self.lock:
                op["status"] = "failed"
                op["error"] = err
            self.emit_error(req, err)
            return
        if cfg.get("result") is not None:
            data = cfg["result"]
        else:
            candidate = stored["candidate"]
            target_id = string_field(candidate, "target_id", "com.example.app")
            package_id = string_field(candidate, "package_id", target_id)
            data = {
                "status": cfg.get("status") or "updated",
                "operation_id": operation_id,
                "target_id": target_id,
                "package_id": package_id,
                "previous_version": string_field(candidate, "current_version", "1.0.0"),
                "version": string_field(candidate, "available_version", "2.0.0"),
                "warnings": cfg.get("warnings") if cfg.get("warnings") is not None else [],
                "state_modified": cfg.get("state_modified") or "yes",
            }
        with self.lock:
            op["status"] = "succeeded"
            op["error"] = None
        self.emit_result(req, data)
        self.write_after_terminal(req, cfg)

    def handle_status(self, req):
        behavior = self.op_config("status")
        self.emit_behavior_events(req, behavior)
        if self.wait_behavior(behavior):
            return
        if self.finish_special(req, behavior):
            return
        if self.emit_configured_error(req, behavior):
            return
        cfg = self.op_config("status")
        if cfg.get("result") is not None:
            self.emit_result(req, cfg["result"])
            self.write_after_terminal(req, behavior)
            return
        input_value = req.get("input") if isinstance(req.get("input"), dict) else {}
        operation_id = string_field(input_value, "operation_id", "")
        with self.lock:
            op = self.ops.get(operation_id)
            if op is None:
                data = {"operation_id": operation_id, "status": "unknown"}
            else:
                data = {"operation_id": operation_id, "status": op["status"]}
                if op["error"] is not None:
                    data["error"] = op["error"]
        self.emit_result(req, data)
        self.write_after_terminal(req, behavior)

    def handle_cancel(self, req):
        behavior = self.op_config("cancel")
        self.emit_behavior_events(req, behavior)
        if self.wait_behavior(behavior):
            return
        if self.finish_special(req, behavior):
            return
        if self.emit_configured_error(req, behavior):
            return
        cfg = self.op_config("cancel")
        input_value = req.get("input") if isinstance(req.get("input"), dict) else {}
        operation_id = string_field(input_value, "operation_id", "")
        accepted = cfg.get("accepted")
        if accepted is None:
            accepted = bool(self.capabilities.get("cancel", False))
        with self.lock:
            op = self.ops.get(operation_id)
        if op is not None and accepted:
            op["cancel_event"].set()
        self.emit_result(req, {"operation_id": operation_id, "accepted": bool(accepted)})
        self.write_after_terminal(req, behavior)

    def handle_rollback(self, req):
        behavior = self.op_config("rollback")
        self.emit_behavior_events(req, behavior)
        if self.wait_behavior(behavior):
            return
        if self.finish_special(req, behavior):
            return
        if self.emit_configured_error(req, behavior):
            return
        cfg = self.op_config("rollback")
        if cfg.get("result") is not None:
            self.emit_result(req, cfg["result"])
            self.write_after_terminal(req, behavior)
            return
        if not self.capabilities.get("rollback", False):
            self.emit_error(req, {
                "code": "unsupported",
                "message": "rollback is not supported by this mock adapter",
                "retryable": False,
                "state_modified": "no",
            })
            self.write_after_terminal(req, behavior)
            return
        input_value = req.get("input") if isinstance(req.get("input"), dict) else {}
        with self.lock:
            self.rollback_seq += 1
            seq = self.rollback_seq
        data = {
            "status": "updated",
            "operation_id": "rollback-%d" % seq,
            "previous_version": string_field(input_value, "current_version", ""),
            "version": string_field(input_value, "requested_version", ""),
            "warnings": [],
            "state_modified": "yes",
        }
        target_id = string_field(input_value, "target_id", "")
        if target_id:
            data["target_id"] = target_id
        package_id = string_field(input_value, "package_id", "")
        if package_id:
            data["package_id"] = package_id
        self.emit_result(req, data)
        self.write_after_terminal(req, behavior)

    def handle_refresh(self, req):
        behavior = self.op_config("refresh")
        self.emit_behavior_events(req, behavior)
        if self.wait_behavior(behavior):
            return
        if self.finish_special(req, behavior):
            return
        if self.emit_configured_error(req, behavior):
            return
        cfg = self.op_config("refresh")
        if cfg.get("result") is not None:
            self.emit_result(req, cfg["result"])
        else:
            self.emit_result(req, {"refreshed": True, "warnings": []})
        self.write_after_terminal(req, behavior)

    def handle(self, req):
        operation = req.get("operation")
        if operation == "describe":
            self.handle_describe(req)
        elif operation == "discover":
            self.handle_discover(req)
        elif operation == "plan":
            self.handle_plan(req)
        elif operation == "apply":
            self.handle_apply(req)
        elif operation == "status":
            self.handle_status(req)
        elif operation == "cancel":
            self.handle_cancel(req)
        elif operation == "rollback":
            self.handle_rollback(req)
        elif operation == "refresh":
            self.handle_refresh(req)
        else:
            self.emit_error(req, {
                "code": "unsupported",
                "message": "unknown mock operation %r" % (operation,),
                "retryable": False,
                "state_modified": "no",
            })


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--scenario", default=os.environ.get("WML_ADAPTER_SCENARIO", ""))
    args = parser.parse_args()
    scenario = DEFAULT_SCENARIO
    if args.scenario:
        try:
            with open(args.scenario, "r", encoding="utf-8") as handle:
                scenario = json.load(handle)
        except OSError as exc:
            sys.stderr.write("mock_adapter: read scenario: %s\n" % exc)
            return 2
        except json.JSONDecodeError as exc:
            sys.stderr.write("mock_adapter: parse scenario: %s\n" % exc)
            return 2
    version = scenario.get("schema_version", 0)
    if version not in (0, 1):
        sys.stderr.write("mock_adapter: unsupported scenario schema %s\n" % version)
        return 2
    record = None
    record_path = scenario.get("record_path")
    if record_path:
        try:
            record = open(record_path, "a", encoding="utf-8")
        except OSError as exc:
            sys.stderr.write("mock_adapter: open record_path: %s\n" % exc)
            return 2
    server = MockServer(scenario, record)
    threads = []
    try:
        for raw_line in sys.stdin.buffer:
            line = raw_line.decode("utf-8", "replace").strip()
            if not line:
                continue
            try:
                req = json.loads(line)
            except json.JSONDecodeError:
                continue
            if not isinstance(req, dict) or not req.get("request_id"):
                continue
            server.record_request(req)
            thread = threading.Thread(target=server.handle, args=(req,), daemon=True)
            threads.append(thread)
            thread.start()
        deadline = time.monotonic() + 0.5
        for thread in threads:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                break
            thread.join(remaining)
        server.flush()
    finally:
        if record is not None:
            record.close()
    return 0


if __name__ == "__main__":
    sys.exit(main())
