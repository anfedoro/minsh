"""Focused regression tests for the final enrollment and runtime hardening pass."""

import asyncio
import sqlite3

import pytest
from fastapi.testclient import TestClient

from minsh_server.config import Settings
from minsh_server.device_crypto import canonical_enrollment_transcript, encode_bytes
from minsh_server.limits import EnrollmentRateLimiter
from minsh_server.main import create_app
from minsh_server.models import EnrollmentMode
from minsh_server.storage import DeviceStore
from tests.enrollment_support import create_new_enrollment, new_key


async def _prove_new(store: DeviceStore, public_key: str, key_id: str, private_key):
    enrollment = await store.create_enrollment(
        mode=EnrollmentMode.NEW,
        candidate_public_key=public_key,
        key_id=key_id,
    )
    transcript = canonical_enrollment_transcript(
        enrollment_id=enrollment.enrollment_id,
        challenge=enrollment.challenge,
        mode=EnrollmentMode.NEW.value,
        key_id=key_id,
        audience=store.public_base_url,
    )
    proof = await store.verify_enrollment_proof(
        enrollment.device_code,
        encode_bytes(private_key.sign(transcript)),
    )
    assert proof is not None
    return proof


async def _prove_reauth(
    store: DeviceStore, connector_id: str, key_id: str, private_key
):
    enrollment = await store.create_enrollment(
        mode=EnrollmentMode.REAUTH,
        target_connector_id=connector_id,
        key_id=key_id,
    )
    transcript = canonical_enrollment_transcript(
        enrollment_id=enrollment.enrollment_id,
        challenge=enrollment.challenge,
        mode=EnrollmentMode.REAUTH.value,
        connector_id=connector_id,
        key_id=key_id,
        audience=store.public_base_url,
    )
    proof = await store.verify_enrollment_proof(
        enrollment.device_code,
        encode_bytes(private_key.sign(transcript)),
    )
    assert proof is not None
    return proof


@pytest.mark.asyncio
async def test_new_retry_with_same_key_is_idempotent_and_owner_isolated(
    tmp_path,
) -> None:
    store = DeviceStore(str(tmp_path / "mux.db"))
    await store.initialize()
    private_key, public_key, key_id = new_key()

    first = await _prove_new(store, public_key, key_id, private_key)
    assert await store.authorize_user_code(first.user_code, "owner") is not None
    issued = await store.issue_access_token(first.device_code)
    assert issued is not None
    first_view, first_token = issued

    retry = await _prove_new(store, public_key, key_id, private_key)
    assert await store.authorize_user_code(retry.user_code, "owner") is not None
    retried = await store.issue_access_token(retry.device_code)
    assert retried is not None
    second_view, second_token = retried
    assert second_view.connector_id == first_view.connector_id
    assert second_view.tunnel_id == first_view.tunnel_id
    assert await store.authenticate_tunnel(first_view.tunnel_id, first_token) is None
    assert (
        await store.authenticate_tunnel(first_view.tunnel_id, second_token) is not None
    )

    foreign = await _prove_new(store, public_key, key_id, private_key)
    assert await store.authorize_user_code(foreign.user_code, "other") is not None
    assert await store.issue_access_token(foreign.device_code) is None
    assert (
        await store.authenticate_tunnel(first_view.tunnel_id, second_token) is not None
    )

    with sqlite3.connect(store.database_path) as connection:
        assert connection.execute("SELECT COUNT(*) FROM connectors").fetchone()[0] == 1
        assert connection.execute("SELECT COUNT(*) FROM tunnels").fetchone()[0] == 1


@pytest.mark.asyncio
async def test_concurrent_finalization_of_one_device_code_is_single_use(
    tmp_path,
) -> None:
    store = DeviceStore(str(tmp_path / "mux.db"))
    await store.initialize()
    enrollment, _ = await create_new_enrollment(store)
    assert await store.authorize_user_code(enrollment.user_code, "owner") is not None
    results = await asyncio.gather(
        store.issue_access_token(enrollment.device_code),
        store.issue_access_token(enrollment.device_code),
    )
    assert sum(result is not None for result in results) == 1
    with sqlite3.connect(store.database_path) as connection:
        assert connection.execute("SELECT COUNT(*) FROM connectors").fetchone()[0] == 1
        assert connection.execute("SELECT COUNT(*) FROM tunnels").fetchone()[0] == 1


def test_reauth_invalidates_old_websocket_and_accepts_new_generation(tmp_path) -> None:
    async def prepare():
        store = DeviceStore(str(tmp_path / "mux.db"))
        await store.initialize()
        enrollment, private_key = await create_new_enrollment(store)
        assert (
            await store.authorize_user_code(enrollment.user_code, "owner") is not None
        )
        issued = await store.issue_access_token(enrollment.device_code)
        assert issued is not None
        return store, enrollment, private_key, issued

    store, initial, private_key, issued = asyncio.run(prepare())
    view, token1 = issued
    app = create_app(
        Settings(database_path=str(tmp_path / "mux.db")), device_store=store
    )
    with TestClient(app) as client:
        with client.websocket_connect(
            f"/v1/tunnels/{view.tunnel_id}/ws",
            headers={"Authorization": f"Bearer {token1}"},
        ) as websocket:
            websocket.send_json(
                {"v": 3, "type": "hello", "device": {"name": "DevHost"}}
            )
            assert websocket.receive_json()["type"] == "ready"

            reauth = asyncio.run(
                _prove_reauth(store, view.connector_id, initial.key_id, private_key)
            )
            assert (
                asyncio.run(store.authorize_user_code(reauth.user_code, "owner"))
                is not None
            )
            response = client.post(
                "/v1/device-enrollments/token",
                json={"device_code": reauth.device_code, "wait_seconds": 0},
            )
            assert response.status_code == 200
            token2 = response.json()["access_token"]
            assert (
                asyncio.run(store.authenticate_tunnel(view.tunnel_id, token1)) is None
            )
            assert (
                asyncio.run(store.authenticate_tunnel(view.tunnel_id, token2))
                is not None
            )
            assert websocket.receive()["code"] == 4003

        with client.websocket_connect(
            f"/v1/tunnels/{view.tunnel_id}/ws",
            headers={"Authorization": f"Bearer {token2}"},
        ) as websocket:
            websocket.send_json(
                {"v": 3, "type": "hello", "device": {"name": "DevHost"}}
            )
            assert websocket.receive_json()["type"] == "ready"


def test_rate_limiter_has_separate_bounded_buckets(monkeypatch) -> None:
    clock = [100.0]
    monkeypatch.setattr("minsh_server.limits.monotonic", lambda: clock[0])
    limiter = EnrollmentRateLimiter(
        window_seconds=10,
        per_source_limit=2,
        global_limit=100,
        user_code_limit=2,
        principal_limit=1,
        max_source_buckets=3,
        max_principal_buckets=2,
    )
    independent = EnrollmentRateLimiter(global_limit=1)
    assert independent.allow_enrollment("source-1")
    assert not independent.allow_enrollment("source-2")
    assert independent.allow_user_code("source-2")
    assert limiter.allow_enrollment("source-1")
    assert limiter.allow_user_code("source-2")
    assert limiter.allow_user_code("source-3")
    assert limiter.allow_user_code_principal("principal-1")
    assert not limiter.allow_user_code_principal("principal-1")
    assert limiter.allow_user_code_principal("principal-2")
    assert limiter.source_bucket_count <= 3
    assert limiter.principal_bucket_count == 2

    clock[0] = 111.0
    assert limiter.allow_enrollment("fresh-source")
    assert limiter.source_bucket_count <= 3
    assert limiter.allow_user_code_principal("fresh-principal")
    assert limiter.principal_bucket_count <= 2


def test_browser_global_is_counted_once_when_source_and_principal_are_checked() -> None:
    limiter = EnrollmentRateLimiter(
        global_limit=2,
        per_source_limit=10,
        user_code_limit=10,
        principal_limit=10,
    )
    assert limiter.allow_user_code("source-1")
    assert limiter.allow_user_code_principal("principal-1")
    assert limiter.allow_user_code("source-2")
    assert limiter.allow_user_code_principal("principal-2")
    assert not limiter.allow_user_code("source-3")


def test_browser_source_and_principal_limits_remain_independent() -> None:
    source_limited = EnrollmentRateLimiter(
        global_limit=10,
        user_code_limit=1,
        principal_limit=10,
    )
    assert source_limited.allow_user_code("source")
    assert not source_limited.allow_user_code("source")

    principal_limited = EnrollmentRateLimiter(
        global_limit=10,
        user_code_limit=10,
        principal_limit=1,
    )
    assert principal_limited.allow_user_code_principal("principal")
    assert not principal_limited.allow_user_code_principal("principal")


@pytest.mark.asyncio
async def test_sqlite_foreign_keys_and_one_tunnel_per_connector_are_enforced(
    tmp_path,
) -> None:
    store = DeviceStore(str(tmp_path / "mux.db"))
    await store.initialize()
    async with await store._connect() as connection:
        foreign_keys = await (
            await connection.execute("PRAGMA foreign_keys")
        ).fetchone()
        assert foreign_keys[0] == 1
        with pytest.raises(sqlite3.IntegrityError):
            await connection.execute(
                "INSERT INTO tunnels(tunnel_id, connector_id, status) VALUES (?, ?, ?)",
                ("orphan", "missing", "ACTIVE"),
            )
