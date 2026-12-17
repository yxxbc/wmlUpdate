#!/usr/bin/env python3
"""Local unit tests for the Spark/APTSS reference adapter using fake commands."""

import hashlib
import json
import os
import stat
import subprocess
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
ADAPTER = os.path.join(HERE, "adapter.py")
NEW_VERSION = "2.68.1"
OLD_VERSION = "2.57.1+dfsg-1ubuntu1"
DEB_NAME = "fastfetch_2.68.1_amd64.deb"
DEB_BYTES = b"fake-fastfetch-deb-payload"
DEB_SHA512 = hashlib.sha512(DEB_BYTES).hexdigest()


def write_executable(path, body):
    with open(path, "w", encoding="utf-8") as handle:
        handle.write(body)
    os.chmod(path, 0o755)


def make_fake_commands(root):
    state_path = os.path.join(root, "installed")
    mode_path = os.path.join(root, "pkexec-mode")
    with open(mode_path, "w") as handle:
        handle.write("ok")
    apt = os.path.join(root, "apt")
    write_executable(apt, """#!/usr/bin/env python3
import os, sys
args = sys.argv[1:]
if "list" in args and "--upgradable" in args:
    version = os.environ.get("FAKE_APT_AVAILABLE", %r)
    current = os.environ.get("FAKE_APT_CURRENT", %r)
    if os.environ.get("FAKE_APT_MODE") == "non-semver":
        current = "1:2.0-1"
    print("Listing...")
    print("fastfetch/unknown %%s amd64 [upgradable from: %%s]" %% (version, current))
    sys.exit(0)
if "download" in args and "--print-uris" in args:
    print("'https://example.test/%%s' %%s %%d SHA512:%%s" %% (%r, %r, len(%r), %r))
    sys.exit(0)
if "download" in args:
    open(os.path.join(os.getcwd(), %r), "wb").write(%r)
    print("Get:1 https://example.test/%%s" %% %r)
    sys.exit(0)
sys.exit(2)
""" % (
        NEW_VERSION, OLD_VERSION, DEB_NAME, DEB_NAME, DEB_BYTES, DEB_SHA512,
        DEB_NAME, DEB_BYTES, DEB_NAME,
    ))
    dpkg = os.path.join(root, "dpkg-query")
    write_executable(dpkg, """#!/usr/bin/env python3
import os, sys
state = %r
version = open(state).read().strip() or %r
print(version + "\\tinstall ok installed")
""" % (state_path, OLD_VERSION))
    pkexec = os.path.join(root, "pkexec")
    write_executable(pkexec, """#!/usr/bin/env python3
import os, sys
mode_path = %r
mode = open(mode_path).read().strip() if os.path.exists(mode_path) else "ok"
if mode == "fail0":
    print("OMG-IT-GOES-WRONG")
    sys.exit(0)
if mode == "fail1":
    print("Package manager quit with exit code 1")
    sys.exit(1)
if mode == "permission":
    print("Error creating textual authentication agent", file=sys.stderr)
    sys.exit(127)
if mode == "dryrun":
    print("dry-run测试仍然失败，放弃安装")
    sys.exit(1)
deb = sys.argv[-3]
if not os.path.isfile(deb):
    print("missing deb")
    sys.exit(1)
open(%r, "w").write(%r)
print("软件包已在主机安装：fastfetch")
""" % (mode_path, state_path, NEW_VERSION))
    config = os.path.join(root, "aptss-apt.conf")
    sourcelist = os.path.join(root, "aptss.list")
    shell_caller = os.path.join(root, "shell-caller.sh")
    for path in (config, sourcelist, shell_caller):
        with open(path, "w") as handle:
            handle.write("fake\n")
    return apt, config, sourcelist, pkexec, shell_caller, dpkg


def run_adapter(root, requests, env_extra=None):
    apt, config, sourcelist, pkexec, shell_caller, dpkg = make_fake_commands(root)
    state = os.path.join(root, "installed")
    with open(state, "w") as handle:
        handle.write(OLD_VERSION)
    env = os.environ.copy()
    env["FAKE_DPKG_STATE"] = state
    if env_extra:
        env.update(env_extra)
    argv = [
        "python3", ADAPTER,
        "--id", "org.wml.spark-aptss",
        "--manager-id", "spark.aptss",
        "--package", "fastfetch",
        "--apt-bin", apt,
        "--apt-config", config,
        "--sourcelist", sourcelist,
        "--pkexec-bin", pkexec,
        "--shell-caller", shell_caller,
        "--dpkg-query", dpkg,
        "--plan-ttl", "300",
        "--discover-timeout", "5",
        "--download-timeout", "5",
        "--apply-timeout", "5",
    ]
    data = "".join(json.dumps(req) + "\n" for req in requests)
    proc = subprocess.run(argv, input=data, text=True, capture_output=True, env=env, timeout=30)
    events = [json.loads(line) for line in proc.stdout.splitlines() if line.strip()]
    return events, proc


def request(request_id, operation, input_obj):
    return {
        "protocol": "wml-update-adapter/v1",
        "request_id": request_id,
        "operation": operation,
        "input": input_obj,
    }


def result_for(events, request_id):
    for event in events:
        if event.get("request_id") == request_id and event.get("type") in ("result", "error"):
            return event
    raise AssertionError("no terminal event for %s: %r" % (request_id, events))


class SparkAdapterTest(unittest.TestCase):
    def test_discover_plan_apply(self):
        root = tempfile.mkdtemp()
        requests = [
            request("d1", "describe", {}),
            request("d2", "discover", {
                "app_id": "com.example.fastfetch", "current_version": OLD_VERSION,
                "targets": ["com.example.fastfetch"], "channel": "stable",
            }),
        ]
        events, proc = run_adapter(root, requests)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        desc = result_for(events, "d1")["data"]
        self.assertEqual(desc["id"], "org.wml.spark-aptss")
        self.assertEqual(desc["manager_ids"], ["spark.aptss"])
        self.assertTrue(desc["capabilities"]["scoped_update"])
        self.assertFalse(desc["capabilities"]["rollback"])
        discover = result_for(events, "d2")["data"]
        self.assertEqual(len(discover["candidates"]), 1)
        candidate = discover["candidates"][0]
        self.assertEqual(candidate["current_version"], OLD_VERSION)
        self.assertEqual(candidate["available_version"], NEW_VERSION)

        root2 = tempfile.mkdtemp()
        plan_req = request("p1", "plan", {
            "target_id": "fastfetch", "current_version": OLD_VERSION, "candidate": candidate,
        })
        # Plan and apply must run in one adapter process (plans are in-memory).
        apt, config, sourcelist, pkexec, shell_caller, dpkg = make_fake_commands(root2)
        state = os.path.join(root2, "installed")
        with open(state, "w") as handle:
            handle.write(OLD_VERSION)
        env = os.environ.copy()
        env["FAKE_DPKG_STATE"] = state
        argv = [
            "python3", ADAPTER, "--package", "fastfetch",
            "--apt-bin", apt, "--apt-config", config, "--sourcelist", sourcelist,
            "--pkexec-bin", pkexec, "--shell-caller", shell_caller, "--dpkg-query", dpkg,
        ]
        process = subprocess.Popen(argv, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, env=env)
        process.stdin.write(json.dumps(plan_req) + "\n")
        process.stdin.flush()
        plan_event = json.loads(process.stdout.readline())
        self.assertEqual(plan_event["type"], "result")
        plan = plan_event["data"]
        self.assertEqual(plan["targets"][0]["available_version"], NEW_VERSION)
        self.assertTrue(plan["requires_privilege"])
        apply_req = request("a1", "apply", {"operation_id": "wml-op-test", "plan": plan})
        process.stdin.write(json.dumps(apply_req) + "\n")
        process.stdin.close()
        apply_events = []
        while True:
            line = process.stdout.readline()
            if not line:
                break
            apply_events.append(json.loads(line))
        process.wait(timeout=10)
        apply_result = result_for(apply_events, "a1")
        self.assertEqual(apply_result["type"], "result", apply_result)
        data = apply_result["data"]
        self.assertEqual(data["status"], "updated")
        self.assertEqual(data["version"], NEW_VERSION)
        self.assertEqual(data["state_modified"], "yes")
        self.assertEqual(open(state).read().strip(), NEW_VERSION)
        self.assertTrue(any(e.get("type") == "progress" and e.get("percent") == 100 for e in apply_events))

    def test_apply_error_detection(self):
        for mode, code, state_modified in (
            ("fail0", "install_failed", "unknown"),
            ("dryrun", "dependency_conflict", "no"),
            ("permission", "permission_denied", "no"),
        ):
            with self.subTest(mode=mode):
                root = tempfile.mkdtemp()
                apt, config, sourcelist, pkexec, shell_caller, dpkg = make_fake_commands(root)
                state = os.path.join(root, "installed")
                with open(state, "w") as handle:
                    handle.write(OLD_VERSION)
                with open(os.path.join(root, "pkexec-mode"), "w") as handle:
                    handle.write(mode)
                env = os.environ.copy()
                argv = [
                    "python3", ADAPTER, "--package", "fastfetch",
                    "--apt-bin", apt, "--apt-config", config, "--sourcelist", sourcelist,
                    "--pkexec-bin", pkexec, "--shell-caller", shell_caller, "--dpkg-query", dpkg,
                ]
                candidate = {
                    "target_id": "fastfetch", "name": "fastfetch",
                    "current_version": OLD_VERSION, "available_version": NEW_VERSION,
                    "channel": "stable", "manager_id": "spark.aptss",
                }
                process = subprocess.Popen(argv, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, env=env)
                process.stdin.write(json.dumps(request("p1", "plan", {"target_id": "fastfetch", "candidate": candidate})) + "\n")
                process.stdin.flush()
                plan = json.loads(process.stdout.readline())["data"]
                process.stdin.write(json.dumps(request("a1", "apply", {"operation_id": "op1", "plan": plan})) + "\n")
                process.stdin.close()
                events = []
                while True:
                    line = process.stdout.readline()
                    if not line:
                        break
                    events.append(json.loads(line))
                process.wait(timeout=10)
                terminal = result_for(events, "a1")
                self.assertEqual(terminal["type"], "error", terminal)
                self.assertEqual(terminal["error"]["code"], code)
                self.assertEqual(terminal["error"]["state_modified"], state_modified)

    def test_non_semver_rejected(self):
        root = tempfile.mkdtemp()
        events, proc = run_adapter(root, [request("d1", "discover", {
            "app_id": "com.example.fastfetch", "current_version": OLD_VERSION,
            "targets": ["com.example.fastfetch"], "channel": "stable",
        })], {"FAKE_APT_MODE": "non-semver"})
        self.assertEqual(proc.returncode, 0, proc.stderr)
        terminal = result_for(events, "d1")
        self.assertEqual(terminal["type"], "error")
        self.assertEqual(terminal["error"]["code"], "unsupported_version")


if __name__ == "__main__":
    unittest.main()
