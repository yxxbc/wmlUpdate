#!/usr/bin/env python3
"""Minimal Python host used by the WML Showcase."""

from __future__ import annotations

import argparse
import os
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[3] / "ecosystem" / "python"))

from wml_update import WmlUpdateError, run  # noqa: E402


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--config", required=True)
    parser.add_argument("--current-version", required=True)
    args = parser.parse_args()
    binary = os.environ.get("WML_UPDATE_BIN", "wml-update")
    try:
        check = run(binary, args.config, "check", current_version=args.current_version)
        result = check.result or {}
        print(
            f"check: {result.get('current_version')} -> {result.get('latest_version')} "
            f"({result.get('status')})"
        )
        if check.status != "update_available":
            print("up to date")
            return 0
        update = run(binary, args.config, "update", current_version=args.current_version)
        updated = update.result or {}
        print(f"apply: {updated.get('previous_version')} -> {updated.get('current_version')} ({update.status})")
        print(f"installed: {updated.get('current_version')}")
        return 0
    except WmlUpdateError as exc:
        print(f"error [{exc.code}]: {exc.message}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
