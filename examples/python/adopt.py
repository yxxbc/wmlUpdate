"""Seed a replacement updater's own SQLite inventory, without importing WML."""

import argparse
import json
import sqlite3
import sys
from contextlib import closing


def adopt(snapshot, expected, database):
    # Expectations must come from the host, never the untrusted snapshot.
    if (not isinstance(snapshot, dict)
            or type(snapshot.get("schema_version")) is not int
            or snapshot != {"schema_version": 1, **expected}):
        raise ValueError("unsupported schema or installation mismatch")
    # Explicit mapping: do not turn a channel into an arbitrary URL or policy.
    tracks = {"stable": "production", "preview": "testing"}
    if expected["channel"] not in tracks:
        raise ValueError("unmapped channel")
    record = (expected["app_id"], expected["installed_version"],
              tracks[expected["channel"]], expected["os"], expected["arch"])
    with closing(sqlite3.connect(database)) as db, db:
        db.execute("BEGIN IMMEDIATE")
        db.execute("CREATE TABLE IF NOT EXISTS inventory "
                   "(id TEXT PRIMARY KEY, version TEXT, track TEXT, os TEXT, arch TEXT)")
        old = db.execute("SELECT id, version, track, os, arch FROM inventory WHERE id=?",
                         (record[0],)).fetchone()
        if old is None:
            db.execute("INSERT INTO inventory VALUES (?, ?, ?, ?, ?)", record)
        elif old != record:
            raise ValueError("destination already has a different installation")
    return record


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("database")
    for field in ("app_id", "installed_version", "channel", "os", "arch"):
        parser.add_argument("--" + field.replace("_", "-"), required=True)
    args = vars(parser.parse_args())
    database = args.pop("database")
    try:
        print(adopt(json.load(sys.stdin), args, database))
    except (ValueError, sqlite3.Error) as exc:
        parser.error(str(exc))
