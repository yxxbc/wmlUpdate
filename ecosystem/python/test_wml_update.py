"""Conformance tests for the Python adapter against a real wml-update binary."""

from __future__ import annotations

import hashlib
import json
import os
import platform
import shutil
import subprocess
import tempfile
import threading
import unittest
import zipfile
from functools import partial
from http.server import BaseHTTPRequestHandler, SimpleHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from wml_update import Server, WmlUpdateError, run


def updater_binary() -> str:
    provided = os.environ.get("WML_UPDATE_BIN")
    if provided:
        return provided
    go = shutil.which("go")
    if not go:
        raise unittest.SkipTest("go toolchain not available and WML_UPDATE_BIN is unset")
    root = Path(__file__).resolve().parents[2]
    out = Path(tempfile.mkdtemp(prefix="wml-py-bin-")) / (
        "wml-update.exe" if os.name == "nt" else "wml-update"
    )
    subprocess.run(
        [go, "build", "-trimpath", "-o", str(out), "./cmd/wml-update"],
        cwd=root,
        check=True,
    )
    return str(out)


def platform_names() -> tuple[str, str]:
    system = platform.system().lower()
    if system == "darwin":
        os_name = "darwin"
    elif system == "windows":
        os_name = "windows"
    else:
        os_name = "linux"
    machine = platform.machine().lower()
    if machine in ("arm64", "aarch64"):
        arch = "arm64"
    else:
        arch = "amd64"
    return os_name, arch


class QuietHandler(SimpleHTTPRequestHandler):
    def log_message(self, format: str, *args: object) -> None:  # noqa: A002
        return


class Feed:
    def __init__(self) -> None:
        self._tmp = tempfile.TemporaryDirectory(prefix="wml-py-feed-")
        self.root = Path(self._tmp.name)
        self.feed = self.root / "feed"
        self.feed.mkdir()
        self.target = self.root / "app" / "current"
        self.target.mkdir(parents=True)
        (self.target / "VERSION").write_text("1.0.0\n", encoding="utf-8")
        (self.target / "app").write_text("app 1.0.0\n", encoding="utf-8")
        self.state = self.root / "state"
        self._write_release()
        handler = partial(QuietHandler, directory=str(self.feed))
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), handler)
        self.thread = threading.Thread(
            target=self.server.serve_forever, kwargs={"poll_interval": 0.05}, daemon=True
        )
        self.thread.start()
        port = self.server.server_address[1]
        self.base_url = f"http://127.0.0.1:{port}"
        os_name, arch = platform_names()
        self.config = self.root / "updater.json"
        self.config.write_text(
            json.dumps(
                {
                    "schema_version": 1,
                    "app_id": "com.wml.python.test",
                    "channel": "stable",
                    "current_version": "1.0.0",
                    "source": {
                        "type": "static",
                        "manifest_url": f"{self.base_url}/manifest.json",
                    },
                    "asset_rules": [
                        {
                            "os": os_name,
                            "arch": arch,
                            "match": "app-*.zip",
                            "format": "zip",
                        }
                    ],
                    "install": {
                        "type": "directory",
                        "path": str(self.target),
                        "keep_backups": 1,
                    },
                    "state_dir": str(self.state),
                    "download": {"timeout": "20s", "retries": 1, "stall_timeout": "4s"},
                }
            ),
            encoding="utf-8",
        )

    def _write_release(self) -> None:
        archive = self.feed / "app-2.0.0.zip"
        with zipfile.ZipFile(archive, "w", zipfile.ZIP_DEFLATED) as zf:
            zf.writestr("VERSION", "2.0.0\n")
            zf.writestr("app", "app 2.0.0\n")
        data = archive.read_bytes()
        digest = hashlib.sha256(data).hexdigest()
        os_name, arch = platform_names()
        manifest = {
            "schema_version": 1,
            "app_id": "com.wml.python.test",
            "channel": "stable",
            "version": "2.0.0",
            "notes": "Python adapter fixture",
            "assets": [
                {
                    "name": "app-2.0.0.zip",
                    "os": os_name,
                    "arch": arch,
                    "url": "app-2.0.0.zip",
                    "sha256": digest,
                    "size": len(data),
                    "format": "zip",
                }
            ],
        }
        (self.feed / "manifest.json").write_text(
            json.dumps(manifest, indent=2) + "\n", encoding="utf-8"
        )

    def corrupt_checksum(self) -> None:
        manifest_path = self.feed / "manifest.json"
        manifest = json.loads(manifest_path.read_text(encoding="utf-8"))
        manifest["assets"][0]["sha256"] = "0" * 64
        manifest_path.write_text(json.dumps(manifest, indent=2) + "\n", encoding="utf-8")

    def close(self) -> None:
        self.server.shutdown()
        self.server.server_close()
        self._tmp.cleanup()


class AdapterTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        cls.binary = updater_binary()

    def setUp(self) -> None:
        self.feed = Feed()
        self.addCleanup(self.feed.close)

    def test_ndjson_check_update_and_recheck(self) -> None:
        seen: list[dict] = []
        check = run(
            self.binary,
            str(self.feed.config),
            "check",
            current_version="1.0.0",
            on_event=seen.append,
        )
        self.assertEqual(check.status, "update_available")
        self.assertEqual(check.result["latest_version"], "2.0.0")
        self.assertTrue(any(ev.get("type") == "result" for ev in seen))

        update = run(
            self.binary,
            str(self.feed.config),
            "update",
            current_version="1.0.0",
        )
        self.assertEqual(update.status, "updated")
        self.assertEqual((self.feed.target / "VERSION").read_text(), "2.0.0\n")

        again = run(
            self.binary,
            str(self.feed.config),
            "check",
            current_version="2.0.0",
        )
        self.assertEqual(again.status, "up_to_date")

    def test_error_code_is_typed(self) -> None:
        self.feed.corrupt_checksum()
        with self.assertRaises(WmlUpdateError) as raised:
            run(
                self.binary,
                str(self.feed.config),
                "update",
                current_version="1.0.0",
            )
        self.assertEqual(raised.exception.code, "integrity")
        self.assertEqual(raised.exception.exit_code, 4)
        self.assertEqual((self.feed.target / "VERSION").read_text(), "1.0.0\n")

    def test_missing_config_is_config_error(self) -> None:
        with self.assertRaises(WmlUpdateError) as raised:
            run(
                self.binary,
                str(self.feed.root / "missing.json"),
                "check",
                current_version="1.0.0",
            )
        self.assertEqual(raised.exception.code, "config")
        self.assertEqual(raised.exception.exit_code, 2)

    def test_http_api_jobs_sse_and_rollback(self) -> None:
        with Server.start(self.binary, str(self.feed.config)) as server:
            self.assertTrue(server.health().get("ok"))
            self.assertEqual(server.info().get("source"), "static")
            checked = server.check("1.0.0")
            self.assertEqual(checked.get("status"), "update_available")

            job = server.update("1.0.0")
            self.assertEqual(job.get("kind"), "update")
            events = list(server.events(job["id"]))
            self.assertTrue(any(ev.get("type") == "result" for ev in events))
            snapshot = server.wait_job(job["id"])
            self.assertEqual(snapshot.get("status"), "succeeded")
            self.assertEqual(snapshot.get("result", {}).get("status"), "updated")
            self.assertEqual((self.feed.target / "VERSION").read_text(), "2.0.0\n")

            rollback = server.rollback()
            snapshot = server.wait_job(rollback["id"])
            self.assertEqual(snapshot.get("status"), "succeeded")
            self.assertEqual(snapshot.get("result", {}).get("status"), "rolled_back")
            self.assertEqual((self.feed.target / "VERSION").read_text(), "1.0.0\n")
            self.assertEqual(server.status().get("installed_version"), "1.0.0")

    def test_pre_cancelled_run_does_not_spawn(self) -> None:
        cancel = threading.Event()
        cancel.set()
        with self.assertRaises(WmlUpdateError) as raised:
            run(
                str(self.feed.root / "missing-binary"),
                str(self.feed.config),
                "check",
                cancel=cancel,
            )
        self.assertEqual(raised.exception.code, "cancelled")

    def test_env_token_fallback_and_closed_server_network_error(self) -> None:
        token = "0123456789abcdef"
        server = Server.start(
            self.binary, str(self.feed.config), env={"WML_UPDATE_TOKEN": token}
        )
        try:
            self.assertEqual(server.token, token)
            self.assertTrue(server.health().get("ok"))
        finally:
            server.close()
        with self.assertRaises(WmlUpdateError) as raised:
            server.health()
        self.assertEqual(raised.exception.code, "network")

    def test_multiline_sse_event(self) -> None:
        class SSEHandler(BaseHTTPRequestHandler):
            def log_message(self, format: str, *args: object) -> None:  # noqa: A002
                return

            def do_GET(self) -> None:  # noqa: N802
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.end_headers()
                self.wfile.write(b'id: 1\ndata: {"ok":\ndata: true}\n\n')

        server = ThreadingHTTPServer(("127.0.0.1", 0), SSEHandler)
        thread = threading.Thread(
            target=server.serve_forever, kwargs={"poll_interval": 0.01}, daemon=True
        )
        thread.start()
        try:
            dummy = type("Proc", (), {"pid": 0})()
            srv = Server(  # type: ignore[arg-type]
                dummy,
                f"http://127.0.0.1:{server.server_address[1]}",
                "token",
                [],
                None,  # type: ignore[arg-type]
            )
            self.assertEqual(list(srv.events("job")), [{"ok": True}])
        finally:
            server.shutdown()
            server.server_close()


if __name__ == "__main__":
    unittest.main()
