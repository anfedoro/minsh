"""Exercise client maintenance through the owner console and actual tunnel."""

import asyncio

from fastapi.testclient import TestClient

from minsh_server.auth.owner import OwnerStore
from minsh_server.config import Settings
from minsh_server.main import create_app
from minsh_server.storage import DeviceStore
from minsh_server.updates import ClientUpdate
from tests.enrollment_support import create_new_enrollment
from tests.owner_support import HEADERS, ORIGIN, Authenticator


def test_update_status_is_bounded():
    for hello in (None, {}, {"updates": True}, {"updates": 2}, {"updates": []}):
        assert ClientUpdate(hello).snapshot()["status"] == "legacy"
    update = ClientUpdate({"version": "0.9.0", "updates": 1})
    for target in ["0.9.0", "0.8.1", "invalid", [], None]:
        update.pending, update.status = "x", "checking"
        update.receive({"id": "x", "status": "available", "target": target})
        assert update.status == "invalid"
    update.pending = "expired"
    assert update.snapshot()["status"] == "timeout"


def test_owner_updates_one_live_client(tmp_path):
    path = str(tmp_path / "db")
    app = create_app(Settings(database_path=path))
    devices = DeviceStore(path)
    with TestClient(app, base_url=ORIGIN, headers=HEADERS) as client:
        def post(action, **data):
            return client.post("/admin/" + action, json=data)

        assert post("check-client", id="a").status_code == 401
        url, _ = asyncio.run(OwnerStore(path, ORIGIN).bootstrap())
        link = url.split("#")[1]
        step = post("begin", link=link, purpose="setup", label="Owner").json()
        credential = Authenticator().sign(step["options"])
        assert post("finish", flow=step["flow"], credential=credential, link=link).is_success
        invite, _ = asyncio.run(create_new_enrollment(devices))
        assert post("approve", code=invite.user_code, id=invite.enrollment_id).is_success
        host, token = asyncio.run(devices.issue_access_token(invite.device_code))
        uid = host.connector_id
        assert post("check-client", id="missing").status_code == 404
        assert post("check-client", id=uid).status_code == 409
        assert post("client-status", id=uid).json()["status"] == "offline"
        endpoint = f"/v1/tunnels/{host.tunnel_id}/ws"
        headers = {"Authorization": "Bearer " + token}
        hello = {"v": 3, "type": "hello", "device": {"name": "Laptop"}, "permissions": 2}
        with client.websocket_connect(endpoint, headers=headers) as ws:
            ws.send_json(hello)
            assert ws.receive_json()["type"] == "ready"
            assert post("client-status", id=uid).json()["status"] == "legacy"
            assert post("check-client", id=uid).status_code == 409

        with client.websocket_connect(endpoint, headers=headers) as ws:
            ws.send_json(dict(hello, client={"version": "0.2.0", "updates": 1}))
            assert ws.receive_json()["type"] == "ready"
            state = client.get("/admin/state").json()["hosts"][0]["client"]
            assert state["version"] == "0.2.0" and state["status"] == "idle"
            assert post("update-client", id=uid, version="1.0.0").status_code == 409
            assert post("check-client", id=uid).is_success
            frame = ws.receive_json()
            assert frame == {"type": "client_update", "id": frame["id"], "target": ""}
            assert post("check-client", id=uid).status_code == 409
            result = {"type": "client_update_result", "status": "available", "target": "1.0.0"}
            ws.send_json(dict(result, id="unrelated"))
            assert post("client-status", id=uid).json()["status"] == "checking"
            ws.send_json(dict(result, id=frame["id"]))
            assert post("client-status", id=uid).json()["status"] == "available"
            assert post("update-client", id=uid, version="2.0.0").status_code == 409
            assert post("update-client", id=uid, version="1.0.0").is_success
            frame = ws.receive_json()
            assert frame == {"type": "client_update", "id": frame["id"], "target": "1.0.0"}
            ws.send_json(dict(result, id=frame["id"], status="config"))
            assert post("client-status", id=uid).json()["status"] == "config"
            assert post("update-client", id=uid, version="1.0.0").status_code == 409
            assert post("revoke-host", id=uid).is_success
            assert post("check-client", id=uid).status_code == 404
