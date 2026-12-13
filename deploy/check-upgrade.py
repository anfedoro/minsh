"""Inspect a MINSH database in place and optionally take a private SQLite backup."""

import argparse
import json
import os
import sqlite3
from contextlib import closing
from pathlib import Path


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--database", type=Path, default=os.getenv("MINSH_DB", "minsh.db")
    )
    parser.add_argument("--backup", type=Path, help="New file in a private directory")
    args = parser.parse_args()
    source = args.database.resolve(strict=True)
    with closing(sqlite3.connect(source.as_uri() + "?mode=ro", uri=True)) as db:
        db.execute("PRAGMA query_only=ON")
        db.execute("BEGIN")
        tables = {
            r[0]
            for r in db.execute("SELECT name FROM sqlite_master WHERE type='table'")
        }
        expected = {"minsh_owner", "minsh_auth_keys", "tunnels", "minsh_metadata"}
        if not expected.issubset(tables) or "mux_metadata" in tables:
            parser.error("Not a MINSH database")

        def count(sql):
            return db.execute(sql).fetchone()[0]

        jobs = 0
        if "minsh_jobs" in tables:
            jobs = count(
                "SELECT count(*) FROM minsh_jobs WHERE state IN ('QUEUED','RUNNING')"
            )
        stats = {
            "active_legacy_jobs": jobs,
            "active_keys": count(
                "SELECT count(*) FROM minsh_auth_keys WHERE revoked_at IS NULL"
            ),
            "authorized_hosts": count(
                "SELECT count(*) FROM tunnels WHERE status='ACTIVE'"
            ),
            "online_hosts": count(
                "SELECT count(*) FROM tunnels WHERE status='ACTIVE' AND runtime_status='ACTIVE'"
            ),
        }
        print(json.dumps(stats), flush=True)
        if jobs:
            parser.error("Wait for active jobs before upgrading")
        if not args.backup:
            return

        dest = args.backup.absolute()
        parent = dest.parent.stat()
        if parent.st_uid != os.geteuid() or parent.st_mode & 0o077:
            parser.error("Backup directory must be private and owned by the operator")
        # SQLite's backup API includes committed WAL data. Reserve a new path
        # exclusively and never replace an earlier backup or the source.
        os.close(os.open(dest, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600))
        try:
            with closing(sqlite3.connect(dest)) as copy:
                db.backup(copy)
                if copy.execute("PRAGMA integrity_check").fetchall() != [("ok",)]:
                    raise RuntimeError("Backup integrity check failed")
        except BaseException:
            dest.unlink(missing_ok=True)
            raise
        print("Private backup verified")


if __name__ == "__main__":
    main()
