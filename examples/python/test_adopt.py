import sqlite3
import tempfile
import unittest
from contextlib import closing
from pathlib import Path

from adopt import adopt


class TestAdopt(unittest.TestCase):
    def test_replay_and_conflict(self):
        host = dict(app_id="example", installed_version="2.0.0-rc.1+abc",
                    channel="preview", os="darwin", arch="arm64")
        snapshot = dict(host, schema_version=1)
        with tempfile.TemporaryDirectory() as root:
            db = Path(root) / "new.db"
            for change in (dict(schema_version=True), dict(schema_version=2),
                           dict(installed_version="1.0.0"), dict(app_id="wrong"),
                           dict(channel="stable"), dict(url="untrusted")):
                with self.assertRaises(ValueError):
                    adopt(dict(snapshot, **change), host, db)
            with self.assertRaises(ValueError):
                adopt(dict(snapshot, channel="dev"), dict(host, channel="dev"), db)
            self.assertFalse(db.exists())
            first = adopt(snapshot, host, db)
            self.assertEqual(first[2], "testing")
            self.assertEqual(first, adopt(snapshot, host, db))
            newer = dict(host, installed_version="3.0.0")
            with self.assertRaises(ValueError):
                adopt(dict(newer, schema_version=1), newer, db)
            with closing(sqlite3.connect(db)) as conn:
                self.assertEqual(conn.execute("SELECT * FROM inventory").fetchall(), [first])
