"""Authenticated MINSH WebSocket transport tests."""

import asyncio
import json
import sqlite3

import pytest
from fastapi.testclient import TestClient
from starlette.websockets import WebSocketDisconnect

from minsh_server.config import Settings
from minsh_server.main import create_app
from minsh_server.models import DeviceMetadata
from minsh_server.storage import DeviceStore
from tests.enrollment_support import create_new_enrollment


def _authorized_store(path: str) -> tuple[DeviceStore, str, str, str]:
    store = DeviceStore(path)
    asyncio.run(store.initialize())
    enrollment, _ = asyncio.run(
        create_new_enrollment(
            store, device=DeviceMetadata(name="devhost", description="Development host")
        )
    )
    assert (
        asyncio.run(store.authorize_user_code(enrollment.user_code, "user-a"))
        is not None
    )
    issued = asyncio.run(store.issue_access_token(enrollment.device_code))
    assert issued is not None
    view, token = issued
    return store, view.tunnel_id, view.connector_id, token


HELLO = {"v": 3, "type": "hello", "device": {"name": "devhost"}}


def test_tunnel_requires_its_own_token(tmp_path):
    store, tid, _, _ = _authorized_store(str(tmp_path / "db"))
    with TestClient(create_app(Settings(database_path=str(tmp_path / "db")))) as client:
        for headers in [{}, {"Authorization": "Bearer wrong-token"}]:
            with (
                pytest.raises(WebSocketDisconnect) as error,
                client.websocket_connect(f"/v1/tunnels/{tid}/ws", headers=headers),
            ):
                pytest.fail("accepted invalid authentication")
            assert error.value.code == 4401
        assert asyncio.run(store.get_tunnel(tid)).status.value == "OFFLINE"


@pytest.mark.parametrize(
    "invalid",
    [
        {"v": 1},
        {"v": 2},
        {"v": 4},
        {"v": 3.0},
        {"permissions": True},
        {"permissions": 3},
        {"type": "catalog"},
        {"version": "x" * 65},
        {"device": {"name": "bad/path"}},
        {"device": {"name": "bad\\path"}},
        {"device": {"name": "bad\nname"}},
    ],
)
def test_bad_handshake_cannot_replace_active_host(tmp_path, invalid):
    path = str(tmp_path / "db")
    store, tid, _, token = _authorized_store(path)
    with TestClient(create_app(Settings(database_path=path))) as client:

        def connect():
            return client.websocket_connect(
                f"/v1/tunnels/{tid}/ws", headers={"Authorization": "Bearer " + token}
            )

        with connect() as healthy:
            healthy.send_json(HELLO | {"permissions": 1})
            ready = healthy.receive_json()
            assert ready["type"] == "ready" and "permissions" not in ready
            with connect() as invalid_peer:
                invalid_peer.send_json(HELLO | invalid)
                assert invalid_peer.receive()["code"] == 4400
            assert asyncio.run(store.get_tunnel(tid)).status.value == "ACTIVE"
            with connect() as replacement:
                replacement.send_json(HELLO | {"permissions": 2})
                ready = replacement.receive_json()
                assert ready["type"] == "ready" and ready["permissions"] == 2
                assert healthy.receive()["code"] == 4001
                assert asyncio.run(store.get_tunnel(tid)).status.value == "ACTIVE"


def test_hello_size_uses_wire_bytes(tmp_path):
    path = str(tmp_path / "db")
    _, tid, _, token = _authorized_store(path)
    wire = json.dumps(HELLO | {"device": {"name": "хост"}}, ensure_ascii=False)
    limit = len(wire.encode())
    with TestClient(
        create_app(Settings(database_path=path, max_runtime_payload_bytes=limit))
    ) as client:

        def connect():
            return client.websocket_connect(
                f"/v1/tunnels/{tid}/ws", headers={"Authorization": "Bearer " + token}
            )

        with connect() as ws:
            ws.send_text(wire + " ")
            assert ws.receive()["code"] == 4400
        with connect() as ws:
            ws.send_text(wire)
            assert ws.receive_json()["type"] == "ready"


def test_revoked_credential_cannot_finish_pending_handshake(tmp_path):
    path = str(tmp_path / "db")
    store, tid, _, token = _authorized_store(path)
    with (
        TestClient(create_app(Settings(database_path=path))) as client,
        client.websocket_connect(
            f"/v1/tunnels/{tid}/ws", headers={"Authorization": "Bearer " + token}
        ) as pending,
    ):
        with sqlite3.connect(path) as db:
            db.execute(
                "UPDATE tunnels SET credential_generation=credential_generation+1 WHERE tunnel_id=?",
                (tid,),
            )
        pending.send_json(HELLO)
        assert pending.receive()["code"] == 4401
        assert asyncio.run(store.get_tunnel(tid)).status.value == "OFFLINE"
