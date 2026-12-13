"""Security regression tests for installation-key enrollment v2."""

import asyncio
from datetime import datetime, timedelta, timezone
import sqlite3

import pytest

from minsh_server.device_crypto import canonical_enrollment_transcript, encode_bytes
from minsh_server.models import DeviceMetadata, EnrollmentMode
from minsh_server.storage import DeviceStore, EnrollmentAlreadyPending
from tests.enrollment_support import create_new_enrollment, new_key


@pytest.mark.asyncio
async def test_invalid_proof_never_creates_durable_device(tmp_path) -> None:
    store = DeviceStore(str(tmp_path / "mux.db"))
    await store.initialize()
    _, public_key, key_id = new_key()
    enrollment = await store.create_enrollment(
        mode=EnrollmentMode.NEW,
        candidate_public_key=public_key,
        key_id=key_id,
    )
    _, wrong_public_key, _ = new_key()
    del wrong_public_key
    assert await store.verify_enrollment_proof(enrollment.device_code, "invalid") is None
    with sqlite3.connect(store.database_path) as connection:
        assert connection.execute("SELECT COUNT(*) FROM connectors").fetchone()[0] == 0
        assert connection.execute("SELECT COUNT(*) FROM tunnels").fetchone()[0] == 0


@pytest.mark.asyncio
async def test_wrong_principal_cannot_reauthenticate_or_rotate_token(tmp_path) -> None:
    store = DeviceStore(str(tmp_path / "mux.db"))
    await store.initialize()
    first, private_key = await create_new_enrollment(store)
    assert await store.authorize_user_code(first.user_code, "owner") is not None
    issued = await store.issue_access_token(first.device_code)
    assert issued is not None
    view, old_token = issued
    reauth = await store.create_enrollment(
        mode=EnrollmentMode.REAUTH,
        target_connector_id=view.connector_id,
        key_id=first.key_id,
    )
    transcript = canonical_enrollment_transcript(
        enrollment_id=reauth.enrollment_id,
        challenge=reauth.challenge,
        mode="REAUTH",
        connector_id=view.connector_id,
        key_id=reauth.key_id,
        audience=store.public_base_url,
    )
    proof = await store.verify_enrollment_proof(
        reauth.device_code,
        encode_bytes(private_key.sign(transcript)),
    )
    assert proof is not None
    assert await store.authorize_user_code(proof.user_code, "attacker") is None
    assert await store.issue_access_token(reauth.device_code) is None
    assert await store.authenticate_tunnel(view.tunnel_id, old_token) is not None


@pytest.mark.asyncio
async def test_explicit_new_same_name_creates_second_logical_device(tmp_path) -> None:
    store = DeviceStore(str(tmp_path / "mux.db"))
    await store.initialize()
    first, _ = await create_new_enrollment(store, device=DeviceMetadata(name="DevHost"))
    assert await store.authorize_user_code(first.user_code, "owner") is not None
    first_issued = await store.issue_access_token(first.device_code)
    assert first_issued is not None
    second, _ = await create_new_enrollment(store, device=DeviceMetadata(name="DevHost"))
    assert await store.authorize_user_code(second.user_code, "owner") is not None
    second_issued = await store.issue_access_token(second.device_code)
    assert second_issued is not None
    assert first_issued[0].connector_id != second_issued[0].connector_id


@pytest.mark.asyncio
async def test_parallel_same_installation_has_one_pending_row(tmp_path) -> None:
    store = DeviceStore(str(tmp_path / "mux.db"))
    await store.initialize()
    _, public_key, key_id = new_key()

    async def create():
        try:
            return await store.create_enrollment(
                mode=EnrollmentMode.NEW,
                candidate_public_key=public_key,
                key_id=key_id,
            )
        except EnrollmentAlreadyPending:
            return None

    results = await asyncio.gather(create(), create())
    with sqlite3.connect(store.database_path) as connection:
        count = connection.execute("SELECT COUNT(*) FROM enrollments").fetchone()[0]
    assert sum(result is not None for result in results) == 1
    assert count == 1


@pytest.mark.asyncio
async def test_expired_enrollments_are_hard_deleted(tmp_path) -> None:
    store = DeviceStore(str(tmp_path / "mux.db"))
    await store.initialize()
    enrollment, _ = await create_new_enrollment(store)
    with sqlite3.connect(store.database_path) as connection:
        connection.execute(
            "UPDATE enrollments SET expires_at = ? WHERE enrollment_id = ?",
            ((datetime.now(timezone.utc) - timedelta(seconds=1)).isoformat(), enrollment.enrollment_id),
        )
    assert await store.cleanup_expired_enrollments() == 1
    with sqlite3.connect(store.database_path) as connection:
        assert connection.execute("SELECT COUNT(*) FROM enrollments").fetchone()[0] == 0
