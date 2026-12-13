"""Upgrade checks run against disposable fixtures only."""

import json
import os
import sqlite3
import subprocess
import sys
from contextlib import closing
from pathlib import Path

CHECK = Path(__file__).parents[1] / "deploy/check-upgrade.py"


def test_upgrade_check_preserves_state_and_blocks_active_jobs(tmp_path):
    source = tmp_path / "test.db"
    copy = tmp_path / "snapshot.db"
    tmp_path.chmod(0o700)

    def check(*args):
        return subprocess.run(
            [sys.executable, "-IB", CHECK, *args],
            env={**os.environ, "MINSH_DB": str(source)},
            timeout=10,
            check=False,
            capture_output=True,
            text=True,
        )

    assert check().returncode and not source.exists()
    with closing(sqlite3.connect(source)) as db:
        db.executescript("""
            PRAGMA journal_mode=WAL;
            CREATE TABLE minsh_metadata(key TEXT);
            CREATE TABLE minsh_owner(recovery TEXT);
            CREATE TABLE minsh_auth_keys(revoked_at INTEGER, secret_digest TEXT);
            CREATE TABLE tunnels(status TEXT,runtime_status TEXT);
            CREATE TABLE minsh_jobs(state TEXT);
            INSERT INTO minsh_owner VALUES ('fixture-secret');
            INSERT INTO minsh_auth_keys VALUES(NULL,'fixture-secret'),(1,'revoked');
            INSERT INTO tunnels VALUES('ACTIVE','ACTIVE'),('ACTIVE','OFFLINE'),('REVOKED','OFFLINE');
            INSERT INTO minsh_jobs VALUES('RUNNING'),('QUEUED'),('FAILED');
        """)
        fail = check("--backup", copy)
        assert fail.returncode and not copy.exists()
        assert "fixture-secret" not in fail.stdout + fail.stderr
        assert json.loads(fail.stdout) == {
            "active_legacy_jobs": 2,
            "active_keys": 1,
            "authorized_hosts": 2,
            "online_hosts": 1,
        }
        db.execute("UPDATE minsh_jobs SET state='FAILED'")
        db.commit()
        assert check().returncode == 0
        assert not copy.exists()
        result = check("--backup", copy)
        assert result.returncode == 0
        assert "fixture-secret" not in result.stdout + result.stderr
        assert copy.stat().st_mode & 0o777 == 0o600
        with closing(sqlite3.connect(copy)) as backup:
            assert backup.execute("SELECT recovery FROM minsh_owner").fetchone() == (
                "fixture-secret",
            )
            assert (
                backup.execute(
                    "SELECT count(*) FROM minsh_jobs WHERE state='FAILED'"
                ).fetchone()[0]
                == 3
            )
        before = copy.read_bytes()
        assert check("--backup", copy).returncode
        assert copy.read_bytes() == before
        assert check("--backup", source).returncode
        assert db.execute("SELECT count(*) FROM minsh_auth_keys").fetchone()[0] == 2
