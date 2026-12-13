"""Serialize server database operations and restore private, offline backups."""

import os
import shutil
import sqlite3
import stat
import tempfile
from contextlib import closing, contextmanager
from pathlib import Path

from minsh_server.auth.owner import OwnerError, OwnerStore
from minsh_server.config import Settings


@contextmanager
def database_lock(path: str, *, restoring=False):
    """Stop startup from opening an empty destination during a restore."""
    import fcntl

    with open(path + ".lock", "a") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise OwnerError(
                "Stop the server before initialization or restore."
            ) from None
        if not restoring:
            with closing(sqlite3.connect(path)) as db:
                if db.execute(
                    "SELECT 1 FROM sqlite_master WHERE type='table' AND name='mux_metadata'"
                ).fetchone():
                    raise OwnerError(
                        "Legacy Mux database detected. Use a new MINSH database and re-pair hosts."
                    )
        yield


def require_empty(path: str):
    if any(
        os.path.lexists(path + suffix) for suffix in ("", "-wal", "-shm", "-journal")
    ):
        raise OwnerError(
            "Restore requires a new database path without SQLite side files."
        )


def check_snapshot(path: Path):
    with closing(sqlite3.connect(path)) as db:
        db.execute("PRAGMA trusted_schema=OFF")
        tables = {
            r[0]
            for r in db.execute("SELECT name FROM sqlite_master WHERE type='table'")
        }
        required = {
            "minsh_owner",
            "minsh_metadata",
            "minsh_auth_keys",
            "minsh_host_grants",
            "passkeys",
            "admin_sessions",
            "tunnels",
            "connectors",
            "enrollments",
            "device_keys",
            "tunnel_closures",
        }
        if (
            not required <= tables
            or "mux_metadata" in tables
            or db.execute("SELECT 1 FROM sqlite_master WHERE type='trigger'").fetchone()
        ):
            raise OwnerError("Expected a complete MINSH backup.")
        if (
            db.execute("PRAGMA integrity_check").fetchall() != [("ok",)]
            or db.execute("PRAGMA foreign_key_check").fetchone()
            or not db.execute(
                "SELECT 1 FROM minsh_metadata WHERE key='realm_id' AND value<>''"
            ).fetchone()
            or not db.execute(
                "SELECT 1 FROM minsh_owner WHERE singleton=1 AND state IN ('active','lost','compromised')"
            ).fetchone()
        ):
            raise OwnerError("Invalid snapshot or owner not yet registered.")
        if (
            "minsh_jobs" in tables
            and db.execute(
                "SELECT 1 FROM minsh_jobs WHERE state IN ('QUEUED','RUNNING')"
            ).fetchone()
        ):
            raise OwnerError("Backup contains unfinished legacy jobs.")
        # Publish one standalone file, including the recovery transaction.
        if db.execute("PRAGMA journal_mode=DELETE").fetchone() != ("delete",):
            raise OwnerError("Could not prepare standalone database.")


async def restore(config: Settings, source: Path, phrase: str) -> str:
    """Never expose an older credential set, even briefly during startup."""
    target = config.database_path
    parent = Path(target).absolute().parent
    try:
        folder = parent.stat()
        if folder.st_uid != os.geteuid() or folder.st_mode & 0o077:
            raise OwnerError("Use a private database directory owned by the server.")
        with (
            database_lock(target, restoring=True),
            tempfile.TemporaryDirectory(dir=parent, prefix=".minsh-restore-") as tmp,
        ):
            require_empty(target)
            stage = Path(tmp) / "snapshot.db"
            with os.fdopen(
                os.open(source, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), "rb"
            ) as f:
                info = os.fstat(f.fileno())
                if not stat.S_ISREG(info.st_mode) or info.st_mode & 0o077:
                    raise OwnerError("Use a private regular backup file.")
                if any(
                    os.path.lexists(str(source) + s)
                    for s in ("-wal", "-shm", "-journal")
                ):
                    raise OwnerError(
                        "Use a standalone backup, not a live SQLite database."
                    )
                with stage.open("xb") as dest:
                    os.fchmod(dest.fileno(), 0o600)
                    shutil.copyfileobj(f, dest)
            check_snapshot(stage)
            store = OwnerStore(str(stage), config.public_base_url)
            link = await store.issue_link("compromised", phrase)
            with closing(sqlite3.connect(stage)) as db, db:
                # A legacy OFFLINE token could otherwise be migrated back to ACTIVE.
                db.execute(
                    "UPDATE tunnels SET status='REVOKED', runtime_status='OFFLINE', token_digest=NULL"
                )
                db.execute("DELETE FROM minsh_host_grants")
                if db.execute("""SELECT 1 WHERE
                    EXISTS (SELECT 1 FROM minsh_auth_keys WHERE revoked_at IS NULL) OR
                    EXISTS (SELECT 1 FROM tunnels WHERE status!='REVOKED' OR token_digest IS NOT NULL) OR
                    EXISTS (SELECT 1 FROM enrollments) OR EXISTS (SELECT 1 FROM passkeys) OR
                    EXISTS (SELECT 1 FROM admin_sessions) OR EXISTS (SELECT 1 FROM minsh_host_grants)
                """).fetchone():
                    raise OwnerError("Cannot verify credential revocation.")
            require_empty(target)
            # Atomic publication on the same filesystem, without replacing an existing file.
            os.link(stage, target)
            return link
    except (OSError, sqlite3.Error) as exc:
        raise OwnerError(
            "Restore failed. Check the backup, path and permissions."
        ) from exc
