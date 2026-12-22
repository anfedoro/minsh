"""Persistent single-owner state. Only the operator CLI can mint setup links."""

import base64
import hmac
import secrets
from contextlib import asynccontextmanager
from pathlib import Path
from time import time
from urllib.parse import urlsplit
from uuid import uuid4

import aiosqlite

from minsh_server.storage import _digest, _now


class OwnerError(RuntimeError):
    """A safe, operator-facing error."""


async def one(db, sql, args=()):
    return await (await db.execute(sql, args)).fetchone()


async def rows(db, sql, args=()):
    return await (await db.execute(sql, args)).fetchall()


class OwnerStore:
    def __init__(self, path: str, origin: str):
        self.path = path
        self.origin = origin.rstrip("/")
        url = urlsplit(self.origin)
        if (
            not url.hostname
            or url.username is not None
            or url.path
            or url.query
            or url.fragment
            or not (url.scheme == "https" or (url.scheme == "http" and url.hostname == "localhost"))
        ):
            raise ValueError("Set MINSH_PUBLIC_BASE_URL to an HTTPS origin or http://localhost:<port>")
        self.rp_id = url.hostname
        self.secure = url.scheme == "https"
        self.cookie = "__Host-minsh" if self.secure else "minsh-local"

    @asynccontextmanager
    async def transaction(self, *, write=True):
        async with aiosqlite.connect(self.path) as db:
            db.row_factory = aiosqlite.Row
            await db.execute("PRAGMA foreign_keys=ON")
            await db.execute("BEGIN IMMEDIATE" if write else "BEGIN")
            yield db
            await db.commit()

    async def initialize(self):
        async with self.transaction() as db:
            await db.execute("""CREATE TABLE IF NOT EXISTS minsh_owner (
                singleton INTEGER PRIMARY KEY CHECK(singleton=1), principal TEXT NOT NULL,
                handle BLOB NOT NULL, state TEXT NOT NULL, link TEXT, deadline INTEGER, recovery TEXT)""")
            await db.execute("""CREATE TABLE IF NOT EXISTS passkeys (
                id TEXT PRIMARY KEY, public_key BLOB NOT NULL, counter INTEGER NOT NULL,
                label TEXT NOT NULL, created TEXT NOT NULL)""")
            await db.execute("""CREATE TABLE IF NOT EXISTS admin_sessions (
                digest TEXT PRIMARY KEY, expires INTEGER NOT NULL)""")
            await db.execute("""CREATE TABLE IF NOT EXISTS minsh_playground_endpoints (
                principal TEXT NOT NULL, base TEXT NOT NULL, PRIMARY KEY(principal, base))""")
            await db.execute("""CREATE TABLE IF NOT EXISTS tunnel_closures (
                tunnel_id TEXT PRIMARY KEY, generation INTEGER NOT NULL)""")
            if await one(db, "SELECT 1 FROM minsh_owner"):
                return
            await db.execute(
                "INSERT INTO minsh_owner VALUES(1, ?, ?, 'setup', NULL, NULL, NULL)",
                (str(uuid4()), secrets.token_bytes(32)),
            )

    async def bootstrap(self) -> tuple[str, str]:
        """Only a never-provisioned installation may issue the offline passphrase."""
        async with self.transaction() as db:
            owner = await one(db, "SELECT * FROM minsh_owner")
            if owner["state"] != "setup" or owner["recovery"] is not None:
                raise OwnerError("Already initialized. Renew a setup link with setup or use recover.")
            # Uniform 160-bit secret. No human-selected passwords are accepted.
            value = base64.b32encode(secrets.token_bytes(20)).decode("ascii")
            phrase = "-".join(value[i : i + 4] for i in range(0, len(value), 4))
            await db.execute("UPDATE minsh_owner SET recovery=?", (_digest(value),))
            return await self._link(db, "setup"), phrase

    async def issue_link(self, reason: str, phrase: str) -> str:
        if not Path(self.path).is_file():
            raise OwnerError("Run init first. Check the database path.")
        async with self.transaction() as db:
            if not await one(db, "SELECT 1 FROM sqlite_master WHERE type='table' AND name='minsh_owner'"):
                raise OwnerError("Run init first.")
            owner = await one(db, "SELECT * FROM minsh_owner")
            value = phrase.strip().upper().replace("-", "").replace(" ", "")
            if not owner["recovery"] or not hmac.compare_digest(owner["recovery"], _digest(value)):
                raise OwnerError("Invalid recovery passphrase.")
            if reason == "setup":
                if owner["state"] != "setup":
                    raise OwnerError("Owner already configured. Use recover instead.")
            elif reason in ("lost", "compromised"):
                if owner["state"] == "setup":
                    raise OwnerError("No owner yet. Use setup instead.")
                await db.execute("DELETE FROM admin_sessions")
                await db.execute("DELETE FROM passkeys")
                if reason == "compromised":
                    await db.execute(
                        "UPDATE minsh_auth_keys SET revoked_at=? WHERE revoked_at IS NULL",
                        (_now().isoformat(),),
                    )
                    await db.execute("DELETE FROM enrollments")
                    await self.revoke_hosts(db, owner["principal"])
            else:
                raise OwnerError("Unknown operation")
            return await self._link(db, reason)

    async def _link(self, db, reason: str) -> str:
        raw = secrets.token_urlsafe(32)
        await db.execute(
            "UPDATE minsh_owner SET state=?, link=?, deadline=?",
            (reason, _digest(raw), int(time()) + 600),
        )
        return f"{self.origin}/admin#{raw}"

    @staticmethod
    async def session(db, raw: str):
        return await one(
            db,
            """SELECT principal FROM minsh_owner, admin_sessions
                             WHERE state='active' AND digest=? AND expires>?""",
            (_digest(raw), time()),
        )

    @staticmethod
    async def new_session(db, previous: str):
        raw = secrets.token_urlsafe(32)
        await db.execute(
            "DELETE FROM admin_sessions WHERE expires<=? OR digest=?", (time(), _digest(previous))
        )
        await db.execute("INSERT INTO admin_sessions VALUES(?, ?)", (_digest(raw), int(time()) + 43200))
        return raw

    @staticmethod
    def valid_link(owner, raw):
        return (
            owner["state"] != "active"
            and owner["link"]
            and owner["deadline"] > time()
            and hmac.compare_digest(owner["link"], _digest(raw))
        )

    @staticmethod
    async def _clear_host_access(db, host):
        # Re-enrollment must not restore prior grants or use an outstanding code.
        await db.execute("DELETE FROM minsh_host_grants WHERE connector_id=?", (host,))
        await db.execute(
            """DELETE FROM enrollments WHERE target_connector_id=? OR
            candidate_key_id IN (SELECT key_id FROM device_keys WHERE connector_id=?)""",
            (host, host),
        )

    @staticmethod
    async def revoke_hosts(db, principal, connector=None):
        revoked = await rows(
            db,
            """UPDATE tunnels SET status='REVOKED', runtime_status='OFFLINE',
                token_digest=NULL, credential_generation=credential_generation+1
                WHERE status='ACTIVE' AND connector_id IN (
                    SELECT connector_id FROM connectors WHERE owner_principal_id=?
                    AND (? IS NULL OR connector_id=?))
                RETURNING tunnel_id, credential_generation, connector_id""",
            (principal, connector, connector),
        )
        for tunnel, generation, host in revoked:
            await OwnerStore._clear_host_access(db, host)
            await db.execute("INSERT OR REPLACE INTO tunnel_closures VALUES (?,?)", (tunnel, generation))
        return revoked

    @staticmethod
    async def delete_revoked_host(db, principal, host):
        # The admin write transaction also serializes us with re-enrollment.
        if not await one(
            db,
            """SELECT 1 FROM connectors JOIN tunnels USING(connector_id)
               WHERE owner_principal_id=? AND connector_id=?
               AND status='REVOKED' AND token_digest IS NULL""",
            (principal, host),
        ):
            return False
        await OwnerStore._clear_host_access(db, host)
        await db.execute("DELETE FROM minsh_counts WHERE connector_id=?", (host,))
        await db.execute("DELETE FROM minsh_service_counts WHERE connector_id=?", (host,))
        await db.execute("DELETE FROM minsh_aliases WHERE connector_id=?", (host,))
        await db.execute("DELETE FROM device_keys WHERE connector_id=?", (host,))
        await db.execute("DELETE FROM tunnels WHERE connector_id=?", (host,))
        await db.execute("DELETE FROM connectors WHERE connector_id=?", (host,))
        return True

    async def pending_closures(self):
        async with self.transaction(write=False) as db:
            return await rows(db, "SELECT tunnel_id, generation FROM tunnel_closures")

    async def acknowledge(self, tunnel, generation):
        async with self.transaction() as db:
            await db.execute(
                "DELETE FROM tunnel_closures WHERE tunnel_id=? AND generation=?", (tunnel, generation)
            )
