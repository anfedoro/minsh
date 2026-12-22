"""SQLite control-plane storage for MINSH enrollment and host metadata."""

import hmac
import re
import secrets
from datetime import UTC, datetime, timedelta
from hashlib import sha256
from pathlib import Path
from typing import Self
from uuid import uuid4

import aiosqlite

from minsh_server.device_crypto import (
    canonical_enrollment_transcript,
    decode_bytes,
    encode_bytes,
    key_id_for_public_key,
    verify_signature,
)
from minsh_server.models import (
    ApiKeyMetadata,
    DeviceMetadata,
    EnrollmentMode,
    EnrollmentSecrets,
    EnrollmentStatus,
    EnrollmentView,
    Principal,
    TunnelCredentialStatus,
    TunnelMetadata,
    TunnelStatus,
)

PAIRING_CODE_PATTERN = re.compile(r"[0-9]{8}")
IDENTIFIER_PATTERN = re.compile(r"^[A-Za-z0-9_.:-]{1,128}$")
DEVICE_CODE_MIN_LENGTH = 32
DEVICE_TTL = timedelta(minutes=10)


class _ManagedConnection:
    """Commit successful SQLite operations and roll back failed ones."""

    def __init__(self, connection: aiosqlite.Connection) -> None:
        self._connection = connection

    async def __aenter__(self) -> Self:
        return self

    async def __aexit__(self, exc_type, exc_value, traceback) -> None:
        if exc_type is None:
            await self._connection.commit()
        else:
            await self._connection.rollback()
        await self._connection.close()

    async def execute(self, *args: object, **kwargs: object) -> aiosqlite.Cursor:
        return await self._connection.execute(*args, **kwargs)


class EnrollmentLimitReached(RuntimeError):
    """Raised when the bounded pending enrollment limit is exhausted."""


class EnrollmentAlreadyPending(RuntimeError):
    """Raised when the same installation already has an active enrollment."""


class ServerRealmChanged(RuntimeError):
    """Raised when a client presents a realm different from this MINSH instance."""


class DeviceReauthFailed(RuntimeError):
    """Raised for any failed durable-device reauthentication validation."""


class DeviceQuotaExceeded(RuntimeError):
    """Raised when a principal has reached the configured device quota."""


class ServerStateInvalid(RuntimeError):
    """Raised when required persistent MINSH metadata is missing or invalid."""


class ApiKeyStore:
    """Dedicated digest-only storage for principal-scoped MCP bearer keys."""

    def __init__(self, database_path: str) -> None:
        self.database_path = database_path
        if database_path != ":memory:":
            Path(database_path).parent.mkdir(parents=True, exist_ok=True)

    async def initialize(self) -> None:
        async with await self._connect() as connection:
            await connection.execute(
                """
                CREATE TABLE IF NOT EXISTS minsh_auth_keys (
                    key_id TEXT PRIMARY KEY,
                    principal_id TEXT NOT NULL,
                    secret_digest TEXT NOT NULL,
                    label TEXT NOT NULL,
                    created_at TEXT NOT NULL,
                    revoked_at TEXT,
                    last_used_at TEXT,
                    agent_name TEXT NOT NULL DEFAULT ''
                )
                """
            )

            key_columns = await (await connection.execute("PRAGMA table_info(minsh_auth_keys)")).fetchall()
            if not any(row["name"] == "agent_name" for row in key_columns):
                await connection.execute("ALTER TABLE minsh_auth_keys ADD COLUMN agent_name TEXT NOT NULL DEFAULT ''")

            await connection.execute("""
                CREATE TABLE IF NOT EXISTS minsh_host_grants (
                    key_id TEXT NOT NULL REFERENCES minsh_auth_keys(key_id) ON DELETE CASCADE,
                    connector_id TEXT NOT NULL, grant_id TEXT NOT NULL,
                    PRIMARY KEY(key_id,connector_id))""")
            columns = await (
                await connection.execute("PRAGMA table_info(minsh_host_grants)")
            ).fetchall()
            if not any(row["name"] == "rules" for row in columns):
                await connection.execute("ALTER TABLE minsh_host_grants ADD COLUMN rules TEXT")
            if not any(row["name"] == "trust_forms" for row in columns):
                await connection.execute(
                    "ALTER TABLE minsh_host_grants ADD COLUMN trust_forms INTEGER NOT NULL DEFAULT 0"
                )
            if not any(row["name"] == "trusted_mcp" for row in columns):
                await connection.execute(
                    "ALTER TABLE minsh_host_grants ADD COLUMN trusted_mcp TEXT NOT NULL DEFAULT '{}'"
                )
            if not any(row["name"] == "grant_id" for row in columns):
                await connection.execute(
                    "ALTER TABLE minsh_host_grants ADD COLUMN grant_id TEXT"
                )
            await connection.execute(
                "UPDATE minsh_host_grants SET grant_id=hex(randomblob(16)) WHERE grant_id IS NULL"
            )
            await connection.execute("""
                CREATE TABLE IF NOT EXISTS minsh_aliases (
                    connector_id TEXT PRIMARY KEY, alias TEXT NOT NULL UNIQUE)""")
            await connection.execute("""
                CREATE TABLE IF NOT EXISTS minsh_counts (
                    day TEXT NOT NULL, connector_id TEXT NOT NULL, outcome TEXT NOT NULL,
                    calls INTEGER NOT NULL, PRIMARY KEY(day,connector_id,outcome))""")

            await connection.execute("""
                CREATE TABLE IF NOT EXISTS minsh_service_counts (
                    day TEXT NOT NULL, connector_id TEXT NOT NULL, service TEXT NOT NULL,
                    outcome TEXT NOT NULL, calls INTEGER NOT NULL,
                    PRIMARY KEY(day,connector_id,service,outcome))""")
            await connection.execute("""
                CREATE TABLE IF NOT EXISTS minsh_access_history (
                    principal TEXT NOT NULL, created TEXT NOT NULL, action TEXT NOT NULL,
                    target TEXT NOT NULL, host TEXT NOT NULL)""")

            await connection.execute("""
                CREATE TABLE IF NOT EXISTS minsh_discoveries (
                    operation TEXT PRIMARY KEY, connector_id TEXT NOT NULL, service TEXT NOT NULL,
                    key_id TEXT NOT NULL, previous_grant TEXT, previous_revision TEXT,
                    revision TEXT, state TEXT NOT NULL, created TEXT NOT NULL)""")
            await connection.execute("""
                CREATE INDEX IF NOT EXISTS minsh_discovery_state
                ON minsh_discoveries(connector_id,state)""")
            # A prepared catalog lives only on the lost connection. No grant
            # was written unless this record also reached committed.
            await connection.execute("UPDATE minsh_discoveries SET state='aborted' WHERE state='preparing'")

    async def pending_catalogs(self, connector_id):
        async with await self._connect() as db:
            cursor = await db.execute("""SELECT service, operation, revision FROM minsh_discoveries
                WHERE connector_id=? AND state='committed'""", (connector_id,))
            return {r["service"]: (r["operation"], r["revision"]) for r in await cursor.fetchall()}

    async def confirm_catalog(self, operation):
        async with await self._connect() as db:
            await db.execute("""UPDATE minsh_discoveries SET state='applied'
                WHERE operation=? AND state='committed'""", (operation,))

    async def count_service(self, connector_id: str, service: str, outcome: str) -> None:
        async with await self._connect() as db:
            await db.execute("""
                INSERT INTO minsh_service_counts
                SELECT date('now'),connector_id,?,?,1 FROM connectors WHERE connector_id=?
                ON CONFLICT(day,connector_id,service,outcome) DO UPDATE SET calls=calls+1
                """, (service, outcome, connector_id))

    async def assign_alias(self, connector_id: str, name: str) -> str:
        async with await self._connect() as db:
            await db.execute("BEGIN IMMEDIATE")
            row = await (
                await db.execute(
                    "SELECT alias FROM minsh_aliases WHERE connector_id=?",
                    (connector_id,),
                )
            ).fetchone()
            if row:
                return row["alias"]
            alias = name + ".host"
            while await (
                await db.execute("SELECT 1 FROM minsh_aliases WHERE alias=?", (alias,))
            ).fetchone():
                alias = f"{name}-{secrets.token_hex(4)}.host"
            await db.execute(
                "INSERT INTO minsh_aliases VALUES (?,?)", (connector_id, alias)
            )
            return alias

    async def routes(self, principal: Principal) -> dict[str, dict]:
        async with await self._connect() as db:
            rows = await (
                await db.execute(
                    """
                SELECT a.alias,c.connector_id,c.device_description,t.tunnel_id,t.credential_generation,
                       g.grant_id,g.rules,g.trust_forms,g.trusted_mcp
                FROM minsh_auth_keys k JOIN minsh_host_grants g USING(key_id)
                JOIN connectors c USING(connector_id)
                JOIN minsh_aliases a USING(connector_id)
                JOIN tunnels t USING(connector_id)
                WHERE k.key_id=? AND k.principal_id=? AND c.owner_principal_id=k.principal_id
                AND k.revoked_at IS NULL AND g.grant_id IS NOT NULL AND t.status='ACTIVE' ORDER BY a.alias
                """,
                    (principal.key_id, principal.id),
                )
            ).fetchall()
            return {r["alias"]: dict(r) for r in rows}

    async def count_denied(self, principal: Principal, host: str) -> str | None:
        # Never attribute guessed names to a different owner.
        async with await self._connect() as db:
            cursor = await db.execute(
                """
                INSERT INTO minsh_counts
                SELECT date('now'),c.connector_id,'denied',1 FROM connectors c
                JOIN minsh_aliases a USING(connector_id)
                WHERE a.alias=? AND c.owner_principal_id=?
                ON CONFLICT(day,connector_id,outcome) DO UPDATE SET calls=calls+1
                RETURNING connector_id
                """,
                (host, principal.id),
            )
            row = await cursor.fetchone()
            return row[0] if row else None

    async def count(self, connector_id: str, outcome: str) -> None:
        async with await self._connect() as db:
            await db.execute(
                """
                INSERT INTO minsh_counts VALUES (date('now'),?,?,1)
                ON CONFLICT(day,connector_id,outcome) DO UPDATE SET calls=calls+1
                """,
                (connector_id, outcome),
            )

    async def create(self, principal_id: str, label: str, agent_name: str = "") -> tuple[ApiKeyMetadata, str]:
        async with await self._connect() as connection:
            return await self.create_in(connection, principal_id, label, agent_name)

    @staticmethod
    async def create_in(
        connection, principal_id: str, label: str, agent_name: str = ""
    ) -> tuple[ApiKeyMetadata, str]:
        key_id = secrets.token_hex(8)
        secret = secrets.token_urlsafe(32)
        raw = f"minshk_{key_id}_{secret}"
        now = _now()
        await connection.execute(
            """INSERT INTO minsh_auth_keys (key_id, principal_id, secret_digest, label, created_at, agent_name)
               VALUES (?, ?, ?, ?, ?, ?)""",
            (key_id, principal_id, _digest(secret), label, now.isoformat(), agent_name),
        )
        return ApiKeyMetadata(
            key_id=key_id, display_prefix=raw[:14], label=label, agent_name=agent_name, created_at=now
        ), raw

    async def list_for_principal(self, principal_id: str) -> list[ApiKeyMetadata]:
        async with await self._connect() as connection:
            rows = await (
                await connection.execute(
                    "SELECT * FROM minsh_auth_keys WHERE principal_id = ? ORDER BY created_at DESC",
                    (principal_id,),
                )
            ).fetchall()
        return [
            ApiKeyMetadata(
                key_id=r["key_id"],
                display_prefix=f"minshk_{r['key_id']}",
                label=r["label"],
                agent_name=r["agent_name"],
                created_at=datetime.fromisoformat(r["created_at"]),
                revoked_at=datetime.fromisoformat(r["revoked_at"])
                if r["revoked_at"]
                else None,
                last_used_at=datetime.fromisoformat(r["last_used_at"])
                if r["last_used_at"]
                else None,
            )
            for r in rows
        ]

    async def authenticate(self, raw: str) -> Principal | None:
        if not raw.startswith("minshk_"):
            return None
        parts = raw.split("_", 2)
        if len(parts) != 3 or not parts[1] or not parts[2]:
            return None
        async with await self._connect() as connection:
            await connection.execute("BEGIN IMMEDIATE")
            row = await (
                await connection.execute(
                    "SELECT * FROM minsh_auth_keys WHERE key_id = ? AND revoked_at IS NULL",
                    (parts[1],),
                )
            ).fetchone()
            if row is None or not hmac.compare_digest(
                row["secret_digest"], _digest(parts[2])
            ):
                return None
            await connection.execute(
                "UPDATE minsh_auth_keys SET last_used_at = ? WHERE key_id = ?",
                (_now().isoformat(), parts[1]),
            )
        return Principal(id=row["principal_id"], key_id=row["key_id"])

    async def revoke(self, principal_id: str, key_id: str) -> bool:
        async with await self._connect() as connection:
            return await self.revoke_in(connection, principal_id, key_id)

    @staticmethod
    async def revoke_in(connection, principal_id: str, key_id: str) -> bool:
        result = await connection.execute(
            "UPDATE minsh_auth_keys SET revoked_at = ? WHERE key_id = ? AND principal_id = ? AND revoked_at IS NULL",
            (_now().isoformat(), key_id, principal_id),
        )
        return result.rowcount == 1

    async def reset(self) -> None:
        async with await self._connect() as connection:
            await connection.execute("DELETE FROM minsh_auth_keys")

    async def _connect(self) -> _ManagedConnection:
        connection = await aiosqlite.connect(self.database_path)
        connection.row_factory = aiosqlite.Row
        await connection.execute("PRAGMA foreign_keys = ON")
        return _ManagedConnection(connection)


class DeviceStore:
    """Persist enrollment, connector and tunnel control-plane state."""

    def __init__(
        self, database_path: str, public_base_url: str = "http://localhost:3600"
    ) -> None:
        self.database_path = database_path
        self.public_base_url = public_base_url.rstrip("/")
        if database_path != ":memory:":
            Path(database_path).parent.mkdir(parents=True, exist_ok=True)

    async def initialize(self) -> None:
        """Create the control-plane schema without creating any device."""
        async with await self._connect() as connection:
            await connection.execute(
                """
                CREATE TABLE IF NOT EXISTS minsh_metadata (
                    key TEXT PRIMARY KEY,
                    value TEXT NOT NULL
                )
                """
            )
            await connection.execute(
                "INSERT OR IGNORE INTO minsh_metadata (key, value) VALUES (?, ?)",
                ("realm_id", str(uuid4())),
            )
            await connection.execute(
                """
                CREATE TABLE IF NOT EXISTS connectors (
                    connector_id TEXT PRIMARY KEY,
                    owner_principal_id TEXT,
                    registered_at TEXT,
                    device_name TEXT NOT NULL DEFAULT 'Unnamed device',
                    device_description TEXT NOT NULL DEFAULT ''
                )
                """
            )
            await self._ensure_column(
                connection,
                "connectors",
                "device_name",
                "TEXT NOT NULL DEFAULT 'Unnamed device'",
            )
            await self._ensure_column(
                connection,
                "connectors",
                "device_description",
                "TEXT NOT NULL DEFAULT ''",
            )
            await connection.execute(
                """
                CREATE TABLE IF NOT EXISTS tunnels (
                    tunnel_id TEXT PRIMARY KEY,
                    connector_id TEXT NOT NULL,
                    token_digest TEXT,
                    status TEXT NOT NULL,
                    runtime_status TEXT NOT NULL DEFAULT 'OFFLINE',
                    credential_generation INTEGER NOT NULL DEFAULT 0,
                    FOREIGN KEY (connector_id) REFERENCES connectors(connector_id)
                )
                """
            )
            await self._ensure_column(
                connection,
                "tunnels",
                "runtime_status",
                "TEXT NOT NULL DEFAULT 'OFFLINE'",
            )
            await self._ensure_column(
                connection,
                "tunnels",
                "credential_generation",
                "INTEGER NOT NULL DEFAULT 0",
            )
            await connection.execute(
                "CREATE UNIQUE INDEX IF NOT EXISTS idx_tunnels_connector_unique "
                "ON tunnels(connector_id)"
            )
            # Runtime connectivity is process-local truth and must be re-established
            # after every restart. Older databases used OFFLINE in status for a
            # still-valid credential, so migrate that value before separating states.
            await connection.execute(
                """
                UPDATE tunnels SET status = ?
                WHERE status = ? AND token_digest IS NOT NULL
                """,
                (TunnelCredentialStatus.ACTIVE.value, TunnelStatus.OFFLINE.value),
            )
            await connection.execute(
                "UPDATE tunnels SET runtime_status = ?",
                (TunnelStatus.OFFLINE.value,),
            )
            # Older releases left grants on revoked hosts. A disconnected host
            # with a valid credential keeps its grants across restarts.
            if await (
                await connection.execute(
                    "SELECT 1 FROM sqlite_master WHERE type='table' AND name='minsh_host_grants'"
                )
            ).fetchone():
                await connection.execute(
                    """DELETE FROM minsh_host_grants WHERE connector_id IN
                    (SELECT connector_id FROM tunnels WHERE status='REVOKED')"""
                )
            await connection.execute(
                """
                CREATE TABLE IF NOT EXISTS device_keys (
                    connector_id TEXT NOT NULL,
                    key_id TEXT NOT NULL,
                    public_key TEXT NOT NULL,
                    created_at TEXT NOT NULL,
                    revoked_at TEXT,
                    PRIMARY KEY (connector_id, key_id),
                    FOREIGN KEY (connector_id) REFERENCES connectors(connector_id)
                )
                """
            )
            await connection.execute(
                "CREATE UNIQUE INDEX IF NOT EXISTS idx_device_keys_active_key "
                "ON device_keys(key_id) WHERE revoked_at IS NULL"
            )
            enrollment_columns = await (
                await connection.execute("PRAGMA table_info(enrollments)")
            ).fetchall()
            if enrollment_columns and "mode" not in {
                row[1] for row in enrollment_columns
            }:
                # Old enrollments already refer to durable devices. They are
                # ephemeral and can be discarded during this development migration.
                await connection.execute(
                    "ALTER TABLE enrollments RENAME TO enrollments_legacy"
                )
            await connection.execute(
                """
                CREATE TABLE IF NOT EXISTS enrollments (
                    enrollment_id TEXT PRIMARY KEY,
                    mode TEXT NOT NULL,
                    candidate_key_id TEXT NOT NULL,
                    candidate_public_key TEXT,
                    target_connector_id TEXT,
                    challenge TEXT NOT NULL,
                    device_code_digest TEXT NOT NULL,
                    user_code_digest TEXT,
                    device_name TEXT NOT NULL DEFAULT 'Unnamed device',
                    device_description TEXT NOT NULL DEFAULT '',
                    status TEXT NOT NULL,
                    created_at TEXT NOT NULL,
                    expires_at TEXT NOT NULL,
                    authorized_at TEXT,
                    authorized_principal_id TEXT,
                    proof_verified_at TEXT
                )
                """
            )
            await connection.execute(
                "CREATE UNIQUE INDEX IF NOT EXISTS idx_enrollments_device_code "
                "ON enrollments(device_code_digest)"
            )
            await connection.execute(
                "CREATE UNIQUE INDEX IF NOT EXISTS idx_enrollments_user_code "
                "ON enrollments(user_code_digest)"
            )
            await connection.execute("DROP TABLE IF EXISTS enrollments_legacy")
        await self.cleanup_expired_enrollments()

    async def reset(self) -> None:
        """Reset all MINSH control-plane tables for development mode."""
        async with await self._connect() as connection:
            legacy_tables = {
                "tools": "DELETE FROM tools",
                "services": "DELETE FROM services",
                "devices": "DELETE FROM devices",
                "registration_sessions": "DELETE FROM registration_sessions",
            }
            for table, statement in legacy_tables.items():
                exists = await (
                    await connection.execute(
                        "SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?",
                        (table,),
                    )
                ).fetchone()
                if exists is not None:
                    await connection.execute(statement)

            await connection.execute("DELETE FROM enrollments")
            await connection.execute("DELETE FROM device_keys")
            await connection.execute("DELETE FROM tunnels")
            await connection.execute("DELETE FROM connectors")

    async def get_realm_id(self) -> str:
        """Return the persistent identity of this MINSH control plane."""
        async with await self._connect() as connection:
            return await self._realm_id(connection)

    async def rotate_realm(self) -> str:
        """Replace the control-plane realm during a full development reset."""
        realm_id = str(uuid4())
        async with await self._connect() as connection:
            result = await connection.execute(
                "UPDATE minsh_metadata SET value = ? WHERE key = ?",
                (realm_id, "realm_id"),
            )
            if result.rowcount != 1:
                raise ServerStateInvalid("MINSH realm metadata is missing")
        return realm_id

    async def create_enrollment(
        self,
        *,
        mode: EnrollmentMode = EnrollmentMode.NEW,
        candidate_public_key: str | None = None,
        key_id: str | None = None,
        target_connector_id: str | None = None,
        expected_realm_id: str | None = None,
        ttl_seconds: int = 600,
        max_pending: int = 100,
        device: DeviceMetadata | None = None,
    ) -> EnrollmentSecrets:
        """Create only an ephemeral challenge; durable devices wait for final exchange."""
        mode = EnrollmentMode(mode)
        if mode is EnrollmentMode.NEW:
            public_key = decode_bytes(candidate_public_key or "", expected_length=32)
            if public_key is None or target_connector_id:
                raise ValueError("Invalid NEW enrollment key")
            key_id = key_id or key_id_for_public_key(public_key)
            if key_id != key_id_for_public_key(public_key):
                raise ValueError("Invalid NEW enrollment key")
        else:
            if not target_connector_id or not key_id or candidate_public_key:
                raise ValueError("Invalid REAUTH enrollment identity")
            public_key = None
        now = _now()
        expires_at = now + timedelta(seconds=ttl_seconds)
        enrollment_id = f"enroll_{secrets.token_urlsafe(18)}"
        device_code = secrets.token_urlsafe(32)
        challenge = encode_bytes(secrets.token_bytes(32))
        async with await self._connect() as connection:
            await connection.execute("BEGIN IMMEDIATE")
            realm_id = await self._realm_id(connection)
            if (
                mode is EnrollmentMode.REAUTH
                and expected_realm_id is not None
                and expected_realm_id != realm_id
            ):
                raise ServerRealmChanged("Enrollment realm does not match")
            if mode is EnrollmentMode.REAUTH:
                key_row = await (
                    await connection.execute(
                        """SELECT 1 FROM connectors c
                       JOIN device_keys k ON k.connector_id = c.connector_id
                       JOIN tunnels t ON t.connector_id = c.connector_id
                       WHERE c.connector_id = ? AND k.key_id = ? AND k.revoked_at IS NULL""",
                        (target_connector_id, key_id),
                    )
                ).fetchone()
                if key_row is None:
                    raise DeviceReauthFailed("Device reauthentication failed")
            await connection.execute(
                "DELETE FROM enrollments WHERE expires_at <= ?",
                (now.isoformat(),),
            )
            pending_row = await (
                await connection.execute(
                    "SELECT COUNT(*) FROM enrollments WHERE status IN (?, ?, ?)",
                    (
                        EnrollmentStatus.CHALLENGE.value,
                        EnrollmentStatus.PENDING_AUTH.value,
                        EnrollmentStatus.AUTHORIZED.value,
                    ),
                )
            ).fetchone()
            pending = pending_row[0]
            if pending >= max_pending:
                raise EnrollmentLimitReached("Pending enrollment limit reached")
            duplicate_query = (
                "SELECT 1 FROM enrollments WHERE candidate_key_id = ? AND status IN (?, ?, ?)"
                if mode is EnrollmentMode.NEW
                else "SELECT 1 FROM enrollments WHERE target_connector_id = ? AND status IN (?, ?, ?)"
            )
            duplicate = await (
                await connection.execute(
                    duplicate_query,
                    (
                        key_id if mode is EnrollmentMode.NEW else target_connector_id,
                        EnrollmentStatus.CHALLENGE.value,
                        EnrollmentStatus.PENDING_AUTH.value,
                        EnrollmentStatus.AUTHORIZED.value,
                    ),
                )
            ).fetchone()
            if duplicate is not None:
                raise EnrollmentAlreadyPending("Enrollment already pending")
            await connection.execute(
                """
                INSERT INTO enrollments
                (enrollment_id, mode, candidate_key_id, candidate_public_key,
                 target_connector_id, challenge, device_code_digest, status,
                 created_at, expires_at, device_name, device_description)
                VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
                """,
                (
                    enrollment_id,
                    mode.value,
                    key_id,
                    candidate_public_key if mode is EnrollmentMode.NEW else None,
                    target_connector_id,
                    challenge,
                    _digest(device_code),
                    EnrollmentStatus.CHALLENGE.value,
                    now.isoformat(),
                    expires_at.isoformat(),
                    device.name if device else "Unnamed device",
                    device.description if device else "",
                ),
            )
        return EnrollmentSecrets(
            enrollment_id=enrollment_id,
            mode=mode,
            key_id=key_id or "",
            challenge=challenge,
            device_code=device_code,
            realm_id=realm_id,
            created_at=now,
            expires_at=expires_at,
        )

    async def verify_enrollment_proof(
        self,
        device_code: str,
        signature: str,
    ) -> EnrollmentSecrets | None:
        """Verify one installation signature and expose the browser code once."""
        if len(device_code) < DEVICE_CODE_MIN_LENGTH:
            return None
        signature_bytes = decode_bytes(signature, expected_length=64)
        if signature_bytes is None:
            return None
        digest = _digest(device_code)
        now = _now()
        async with await self._connect() as connection:
            await connection.execute("BEGIN IMMEDIATE")
            realm_id = await self._realm_id(connection)
            row = await (
                await connection.execute(
                    "SELECT * FROM enrollments WHERE device_code_digest = ? AND status = ?",
                    (digest, EnrollmentStatus.CHALLENGE.value),
                )
            ).fetchone()
            if row is None or not hmac.compare_digest(
                row["device_code_digest"], digest
            ):
                return None
            if datetime.fromisoformat(row["expires_at"]) <= now:
                await connection.execute(
                    "DELETE FROM enrollments WHERE enrollment_id = ?",
                    (row["enrollment_id"],),
                )
                return None
            if row["mode"] == EnrollmentMode.NEW.value:
                public_key = decode_bytes(
                    row["candidate_public_key"] or "", expected_length=32
                )
            else:
                key_row = await (
                    await connection.execute(
                        """SELECT public_key FROM device_keys
                       WHERE connector_id = ? AND key_id = ? AND revoked_at IS NULL""",
                        (row["target_connector_id"], row["candidate_key_id"]),
                    )
                ).fetchone()
                public_key = (
                    decode_bytes(key_row["public_key"], expected_length=32)
                    if key_row is not None
                    else None
                )
            transcript = canonical_enrollment_transcript(
                enrollment_id=row["enrollment_id"],
                challenge=row["challenge"],
                mode=row["mode"],
                key_id=row["candidate_key_id"],
                audience=self.public_base_url,
                connector_id=row["target_connector_id"],
            )
            if public_key is None or not verify_signature(
                public_key, signature_bytes, transcript
            ):
                return None
            user_code = f"{secrets.randbelow(100_000_000):08d}"
            await connection.execute(
                """UPDATE enrollments
                   SET user_code_digest = ?, status = ?, proof_verified_at = ?
                   WHERE enrollment_id = ? AND status = ?""",
                (
                    _digest(user_code),
                    EnrollmentStatus.PENDING_AUTH.value,
                    now.isoformat(),
                    row["enrollment_id"],
                    EnrollmentStatus.CHALLENGE.value,
                ),
            )
        return EnrollmentSecrets(
            enrollment_id=row["enrollment_id"],
            mode=EnrollmentMode(row["mode"]),
            key_id=row["candidate_key_id"],
            challenge=row["challenge"],
            device_code=device_code,
            user_code=user_code,
            realm_id=realm_id,
            created_at=datetime.fromisoformat(row["created_at"]),
            expires_at=datetime.fromisoformat(row["expires_at"]),
            connector_id=row["target_connector_id"],
        )

    async def mark_tunnel_online(
        self, tunnel_id: str, *, credential_generation: int, metadata: DeviceMetadata
    ) -> bool:
        """Publish the host metadata and live status for one credential generation."""
        async with await self._connect() as connection:
            result = await connection.execute(
                """UPDATE tunnels SET runtime_status = ?
                   WHERE tunnel_id = ? AND status = ? AND credential_generation = ?""",
                (
                    TunnelStatus.ACTIVE.value,
                    tunnel_id,
                    TunnelCredentialStatus.ACTIVE.value,
                    credential_generation,
                ),
            )
            if result.rowcount != 1:
                return False
            await connection.execute(
                """UPDATE connectors SET device_name = ?, device_description = ?
                   WHERE connector_id = (SELECT connector_id FROM tunnels WHERE tunnel_id = ?)""",
                (metadata.name, metadata.description, tunnel_id),
            )
            return True

    async def mark_tunnel_offline(
        self, tunnel_id: str, *, credential_generation: int
    ) -> bool:
        """Only disconnect the matching credential generation."""
        async with await self._connect() as connection:
            result = await connection.execute(
                """UPDATE tunnels SET runtime_status = ?
                   WHERE tunnel_id = ? AND status = ? AND credential_generation = ?""",
                (
                    TunnelStatus.OFFLINE.value,
                    tunnel_id,
                    TunnelCredentialStatus.ACTIVE.value,
                    credential_generation,
                ),
            )
            return result.rowcount == 1

    async def authorize_user_code(
        self, user_code: str, principal_id: str
    ) -> EnrollmentView | None:
        async with await self._connect() as connection:
            await connection.execute("BEGIN IMMEDIATE")
            return await self.authorize_in(connection, user_code, principal_id)

    @staticmethod
    async def authorize_in(
        connection, user_code: str, principal_id: str, enrollment_id: str | None = None
    ) -> EnrollmentView | None:
        """Authorize a proven ephemeral enrollment for the local owner."""
        if PAIRING_CODE_PATTERN.fullmatch(user_code) is None:
            return None
        digest = _digest(user_code)
        now = _now()
        row = await (
            await connection.execute(
                """
            SELECT * FROM enrollments
            WHERE user_code_digest = ? AND status = ? AND expires_at > ?
            """,
                (digest, EnrollmentStatus.PENDING_AUTH.value, now.isoformat()),
            )
        ).fetchone()
        if row is None or not hmac.compare_digest(row["user_code_digest"], digest):
            return None
        if enrollment_id is not None and row["enrollment_id"] != enrollment_id:
            return None
        if row["mode"] == EnrollmentMode.REAUTH.value:
            owner = await (
                await connection.execute(
                    """SELECT c.owner_principal_id FROM connectors c
                   JOIN device_keys k ON k.connector_id = c.connector_id
                   WHERE c.connector_id = ? AND k.key_id = ? AND k.revoked_at IS NULL""",
                    (row["target_connector_id"], row["candidate_key_id"]),
                )
            ).fetchone()
            if owner is None or owner["owner_principal_id"] != principal_id:
                await connection.execute(
                    "UPDATE enrollments SET status = ?, user_code_digest = NULL WHERE enrollment_id = ?",
                    (EnrollmentStatus.REVOKED.value, row["enrollment_id"]),
                )
                return None
        await connection.execute(
            """
            UPDATE enrollments
            SET user_code_digest = NULL, status = ?, authorized_at = ?,
                authorized_principal_id = ?
            WHERE enrollment_id = ? AND status = ?
            """,
            (
                EnrollmentStatus.AUTHORIZED.value,
                now.isoformat(),
                principal_id,
                row["enrollment_id"],
                EnrollmentStatus.PENDING_AUTH.value,
            ),
        )
        row = dict(row)
        row["authorized_principal_id"] = principal_id
        return DeviceStore._enrollment_view(row).model_copy(
            update={"status": EnrollmentStatus.AUTHORIZED}
        )

    async def lookup_device_code(self, device_code: str) -> EnrollmentView | None:
        """Look up non-secret enrollment state by a device code."""
        if len(device_code) < DEVICE_CODE_MIN_LENGTH:
            return None
        digest = _digest(device_code)
        async with await self._connect() as connection:
            row = await (
                await connection.execute(
                    "SELECT * FROM enrollments WHERE device_code_digest = ?",
                    (digest,),
                )
            ).fetchone()
        if row is None or not hmac.compare_digest(row["device_code_digest"], digest):
            return None
        if datetime.fromisoformat(row["expires_at"]) <= _now():
            async with await self._connect() as connection:
                await connection.execute(
                    "DELETE FROM enrollments WHERE enrollment_id = ?",
                    (row["enrollment_id"],),
                )
            return None
        return self._enrollment_view(row)

    @staticmethod
    async def _check_device_quota(connection, principal_id: str, limit: int) -> None:
        count = await (
            await connection.execute(
                """SELECT COUNT(*) FROM connectors JOIN tunnels USING(connector_id)
               WHERE owner_principal_id = ? AND tunnels.status = 'ACTIVE'""",
                (principal_id,),
            )
        ).fetchone()
        if count[0] >= limit:
            raise DeviceQuotaExceeded("Device quota exceeded")

    async def issue_access_token(
        self,
        device_code: str,
        *,
        max_devices_per_principal: int = 10,
    ) -> tuple[EnrollmentView, str] | None:
        """Finalize enrollment atomically and rotate the tunnel credential."""
        if len(device_code) < DEVICE_CODE_MIN_LENGTH:
            return None
        digest = _digest(device_code)
        now = _now()
        token = secrets.token_urlsafe(32)
        async with await self._connect() as connection:
            await connection.execute("BEGIN IMMEDIATE")
            realm_id = await self._realm_id(connection)
            row = await (
                await connection.execute(
                    "SELECT * FROM enrollments WHERE device_code_digest = ?",
                    (digest,),
                )
            ).fetchone()
            if row is None or not hmac.compare_digest(
                row["device_code_digest"], digest
            ):
                return None
            if datetime.fromisoformat(row["expires_at"]) <= now:
                await connection.execute(
                    "DELETE FROM enrollments WHERE enrollment_id = ?",
                    (row["enrollment_id"],),
                )
                return None
            if row["status"] != EnrollmentStatus.AUTHORIZED.value:
                return None
            principal_id = row["authorized_principal_id"]
            if not principal_id:
                return None
            credential_rotated = False
            if row["mode"] == EnrollmentMode.NEW.value:
                existing_key = await (
                    await connection.execute(
                        """SELECT k.connector_id, k.public_key, c.owner_principal_id,
                              t.tunnel_id, t.credential_generation, t.status
                       FROM device_keys k
                       JOIN connectors c ON c.connector_id = k.connector_id
                       JOIN tunnels t ON t.connector_id = c.connector_id
                       WHERE k.key_id = ? AND k.revoked_at IS NULL""",
                        (row["candidate_key_id"],),
                    )
                ).fetchone()
                if existing_key is not None:
                    same_public_key = hmac.compare_digest(
                        existing_key["public_key"],
                        row["candidate_public_key"] or "",
                    )
                    if (
                        not same_public_key
                        or existing_key["owner_principal_id"] != principal_id
                    ):
                        await connection.execute(
                            "DELETE FROM enrollments WHERE enrollment_id = ?",
                            (row["enrollment_id"],),
                        )
                        return None
                    if existing_key["status"] != TunnelCredentialStatus.ACTIVE.value:
                        await self._check_device_quota(
                            connection, principal_id, max_devices_per_principal
                        )
                    connector_id = existing_key["connector_id"]
                    tunnel_id = existing_key["tunnel_id"]
                    credential_generation = existing_key["credential_generation"] + 1
                    result = await connection.execute(
                        """UPDATE tunnels
                           SET token_digest = ?, status = ?, credential_generation = ?
                           WHERE tunnel_id = ?""",
                        (
                            _digest(token),
                            TunnelCredentialStatus.ACTIVE.value,
                            credential_generation,
                            tunnel_id,
                        ),
                    )
                    if result.rowcount != 1:
                        return None
                    credential_rotated = True
                else:
                    await self._check_device_quota(
                        connection, principal_id, max_devices_per_principal
                    )
                    connector_id = str(uuid4())
                    tunnel_id = f"tunnel_{secrets.token_urlsafe(18)}"
                    credential_generation = 1
                    await connection.execute(
                        """INSERT INTO connectors
                           (connector_id, owner_principal_id, registered_at, device_name, device_description)
                           VALUES (?, ?, ?, ?, ?)""",
                        (
                            connector_id,
                            principal_id,
                            now.isoformat(),
                            row["device_name"],
                            row["device_description"],
                        ),
                    )
                    await connection.execute(
                        """INSERT INTO device_keys
                           (connector_id, key_id, public_key, created_at)
                           VALUES (?, ?, ?, ?)""",
                        (
                            connector_id,
                            row["candidate_key_id"],
                            row["candidate_public_key"],
                            now.isoformat(),
                        ),
                    )
                    await connection.execute(
                        """INSERT INTO tunnels
                           (tunnel_id, connector_id, token_digest, status,
                            runtime_status, credential_generation)
                           VALUES (?, ?, ?, ?, ?, ?)""",
                        (
                            tunnel_id,
                            connector_id,
                            _digest(token),
                            TunnelCredentialStatus.ACTIVE.value,
                            TunnelStatus.OFFLINE.value,
                            credential_generation,
                        ),
                    )
            else:
                connector_id = row["target_connector_id"]
                tunnel_row = await (
                    await connection.execute(
                        """SELECT t.tunnel_id, t.credential_generation, t.status, c.owner_principal_id
                       FROM tunnels t JOIN connectors c ON c.connector_id = t.connector_id
                       JOIN device_keys k ON k.connector_id = c.connector_id
                       WHERE t.connector_id = ? AND k.key_id = ? AND k.revoked_at IS NULL""",
                        (connector_id, row["candidate_key_id"]),
                    )
                ).fetchone()
                if (
                    tunnel_row is None
                    or tunnel_row["owner_principal_id"] != principal_id
                ):
                    raise DeviceReauthFailed("Device reauthentication failed")
                if tunnel_row["status"] != TunnelCredentialStatus.ACTIVE.value:
                    await self._check_device_quota(
                        connection, principal_id, max_devices_per_principal
                    )
                tunnel_id = tunnel_row["tunnel_id"]
                credential_generation = tunnel_row["credential_generation"] + 1
                result = await connection.execute(
                    """UPDATE tunnels
                       SET token_digest = ?, status = ?, credential_generation = ?
                       WHERE tunnel_id = ?""",
                    (
                        _digest(token),
                        TunnelCredentialStatus.ACTIVE.value,
                        credential_generation,
                        tunnel_id,
                    ),
                )
                if result.rowcount != 1:
                    return None
                credential_rotated = True
            await connection.execute(
                "DELETE FROM enrollments WHERE enrollment_id = ? AND status = ?",
                (row["enrollment_id"], EnrollmentStatus.AUTHORIZED.value),
            )
            view = EnrollmentView(
                enrollment_id=row["enrollment_id"],
                mode=EnrollmentMode(row["mode"]),
                connector_id=connector_id,
                tunnel_id=tunnel_id,
                key_id=row["candidate_key_id"],
                realm_id=realm_id,
                status=EnrollmentStatus.CONSUMED,
                expires_at=datetime.fromisoformat(row["expires_at"]),
                credential_generation=credential_generation,
                credential_rotated=credential_rotated,
            )
        return view, token

    async def cleanup_expired_enrollments(self, limit: int = 100) -> int:
        """Hard-delete a bounded batch of expired ephemeral enrollments."""
        async with await self._connect() as connection:
            result = await connection.execute(
                """DELETE FROM enrollments WHERE enrollment_id IN (
                   SELECT enrollment_id FROM enrollments WHERE expires_at <= ? LIMIT ?
                )""",
                (_now().isoformat(), limit),
            )
        return result.rowcount

    async def authenticate_tunnel(
        self, tunnel_id: str, token: str
    ) -> TunnelMetadata | None:
        """Validate a bearer token for exactly one tunnel."""
        if not tunnel_id or not token:
            return None
        async with await self._connect() as connection:
            row = await (
                await connection.execute(
                    """
                SELECT tunnel_id, connector_id, token_digest, status, runtime_status,
                       credential_generation
                FROM tunnels WHERE tunnel_id = ?
                """,
                    (tunnel_id,),
                )
            ).fetchone()
        if row is None or row["status"] != TunnelCredentialStatus.ACTIVE.value:
            return None
        candidate = _digest(token)
        if row["token_digest"] is None or not hmac.compare_digest(
            row["token_digest"], candidate
        ):
            return None
        return TunnelMetadata(
            id=row["tunnel_id"],
            connector_id=row["connector_id"],
            status=TunnelStatus(row["runtime_status"]),
            credential_generation=row["credential_generation"],
        )

    async def get_tunnel(self, tunnel_id: str) -> TunnelMetadata | None:
        """Return tunnel metadata without owner or token data."""
        async with await self._connect() as connection:
            row = await (
                await connection.execute(
                    """SELECT tunnel_id, connector_id, runtime_status, credential_generation
                   FROM tunnels WHERE tunnel_id = ?""",
                    (tunnel_id,),
                )
            ).fetchone()
        if row is None:
            return None
        return TunnelMetadata(
            id=row["tunnel_id"],
            connector_id=row["connector_id"],
            status=TunnelStatus(row["runtime_status"]),
            credential_generation=row["credential_generation"],
        )

    async def _connect(self) -> _ManagedConnection:
        connection = await aiosqlite.connect(self.database_path)
        connection.row_factory = aiosqlite.Row
        await connection.execute("PRAGMA foreign_keys = ON")
        return _ManagedConnection(connection)

    @staticmethod
    async def _realm_id(connection: _ManagedConnection) -> str:
        """Load the required persistent MINSH realm from an open transaction."""
        row = await (
            await connection.execute(
                "SELECT value FROM minsh_metadata WHERE key = ?",
                ("realm_id",),
            )
        ).fetchone()
        realm_id = row["value"] if row is not None else None
        if not isinstance(realm_id, str) or not realm_id:
            raise ServerStateInvalid("MINSH realm metadata is missing")
        return realm_id

    @staticmethod
    async def _ensure_column(
        connection: _ManagedConnection,
        table: str,
        column: str,
        definition: str,
    ) -> None:
        """Add one metadata column to databases created before device metadata."""
        columns = await (
            await connection.execute(f"PRAGMA table_info({table})")
        ).fetchall()
        if column not in {row[1] for row in columns}:
            await connection.execute(
                f"ALTER TABLE {table} ADD COLUMN {column} {definition}"
            )

    @staticmethod
    def _enrollment_view(row: aiosqlite.Row) -> EnrollmentView:
        return EnrollmentView(
            enrollment_id=row["enrollment_id"],
            mode=EnrollmentMode(row["mode"]),
            connector_id=row.get("target_connector_id")
            if hasattr(row, "get")
            else row["target_connector_id"],
            tunnel_id=None,
            key_id=row["candidate_key_id"],
            status=EnrollmentStatus(row["status"]),
            expires_at=datetime.fromisoformat(row["expires_at"]),
        )


def _now() -> datetime:
    return datetime.now(UTC)


def _digest(value: str) -> str:
    return sha256(value.encode("utf-8")).hexdigest()
