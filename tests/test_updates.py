"""Exercise client maintenance through the owner console and actual tunnel."""

import asyncio
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager

import pytest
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


@contextmanager
def enrolled_host(tmp_path):
    path = str(tmp_path / "db")
    app = create_app(Settings(database_path=path))
    devices = DeviceStore(path)
    with TestClient(app, base_url=ORIGIN, headers=HEADERS) as client:
        def post(action, **data):
            return client.post("/admin/" + action, json=data)

        assert post("check-client", id="a").status_code == 401
        assert post("restore-service", id="a").status_code == 401
        assert post("rediscover", id="a").status_code == 401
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
        yield client, post, uid, endpoint, headers, hello


@pytest.mark.parametrize("reason", ["config", "install_directory", "install_binary", "install_owner"])
def test_owner_updates_one_live_client(tmp_path, reason):
    with enrolled_host(tmp_path) as (client, post, uid, endpoint, headers, hello):
        with client.websocket_connect(endpoint, headers=headers) as ws:
            ws.send_json(hello)
            assert ws.receive_json()["type"] == "ready"
            assert post("client-status", id=uid).json()["status"] == "legacy"
            assert post("check-client", id=uid).status_code == 409
            assert post("rediscover", id=uid, service="old.mcp").status_code == 409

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
            ws.send_json(dict(result, id=frame["id"], status=reason))
            assert post("client-status", id=uid).json()["status"] == reason
            assert post("update-client", id=uid, version="1.0.0").status_code == 409
            assert post("revoke-host", id=uid).is_success
            assert post("check-client", id=uid).status_code == 404


def test_rediscover_and_restore_one_service(tmp_path):
    with enrolled_host(tmp_path) as (client, post, uid, endpoint, headers, hello):
        name, pin = "one.mcp", "a" * 64
        inventory = dict(os="linux", arch="amd64", resources=[
            dict(kind="mcp", path=name, discovery="auto", catalog="ready",
                 provider_id=pin, rediscover=True, staged=True, revision="b"*64),
            dict(kind="mcp", path="two.mcp", rediscover=True),
        ])
        with client.websocket_connect(endpoint, headers=headers) as ws, ThreadPoolExecutor(1) as pool:
            ws.send_json(dict(hello, inventory=inventory))
            assert ws.receive_json()["type"] == "ready"
            original = {"docs": "lr", "one.mcp/bin/remove": "auto-x", "two.mcp/bin/get": "ask"}
            for label in ("First", "Second"):
                assert post("create-key", label=label, hosts=[uid], rules={uid: original},
                            trusted_mcp={uid: {name: pin}}).is_success

            def keys():
                return {k["label"]: k for k in client.get("/admin/state").json()["keys"]}

            key = keys()["First"]["id"]
            assert post("rediscover", id=uid, service="docs").status_code == 409
            assert post("restore-service", id=uid, service=name, key="unknown").status_code == 409

            def refresh(status, *, reset=True, concurrent=False, operation=None):
                args = dict(id=uid, service=name)
                if operation:
                    args["operation"] = operation
                if reset:
                    args["key"] = key
                task = pool.submit(post, "restore-service" if reset else "rediscover", **args)
                frame = ws.receive_json()
                assert frame == {"type": "rediscover", "id": frame["id"], "target": name}
                if concurrent:
                    assert post("grant-hosts", id=key, hosts=[uid], rules={uid: {}}).is_success
                if status == "ready":
                    inventory["resources"][0]["revision"] = frame["id"] * 2
                    ws.send_json(dict(type="rediscover_prepared", id=frame["id"], inventory=inventory))
                    decision = ws.receive_json()
                    assert decision == dict(type="rediscover_decision", id=frame["id"], accepted=not concurrent)
                    if not concurrent:
                        ws.send_json(dict(type="invalidate", version=frame["id"] * 2, inventory=inventory))
                ws.send_json(dict(type="rediscover_result", id=frame["id"], status=status))
                return task.result(5).status_code

            for tool, risk in [("read", "safe"), ("add", "unsafe"), ("remove", "harmful")]:
                inventory["resources"].append(dict(kind="tool", path=name + "/bin/" + tool,
                    mode="x", available=True, local_mode="allow", risk=risk))
            inventory["resources"].append(dict(kind="tool", path=name + "/bin/private",
                mode="x", available=True, local_mode="deny", host_restriction="tool_modes", risk="safe"))
            assert refresh("busy") == refresh("failed") == 409
            assert refresh("ready", reset=False) == 200
            device = next(h for h in client.get("/admin/state").json()["hosts"] if h["id"] == uid)
            assert device["inventory"]["resources"][-1]["host_restriction"] == "tool_modes"
            assert keys()["First"]["rules"][uid] == original
            assert refresh("ready", operation="a"*32) == 200
            assert post("restore-service", id=uid, service=name, key=key, operation="a"*32).is_success
            assert sum(h["action"] == "restore-service" for h in client.get("/admin/state").json()["history"]) == 1
            assert keys()["First"]["rules"][uid] == {
                "docs": "lr", "two.mcp/bin/get": "ask",
                "one.mcp/bin/read": "auto-safe", "one.mcp/bin/add": "auto-unsafe",
            }
            assert refresh("ready", concurrent=True) == 409
            assert keys()["First"]["rules"][uid] == {}
            assert keys()["Second"]["rules"][uid] == original


def test_manual_restore_skips_tools_outside_host_list():
    from types import SimpleNamespace

    from minsh_server.auth.admin import restored_rules

    channel = SimpleNamespace(inventory={"resources": [
        dict(kind="mcp", path="mail.mcp", rediscover=True),
        dict(kind="tool", path="mail.mcp/bin/read", available=True, local_mode="allow"),
        dict(kind="tool", path="mail.mcp/bin/send", available=True, local_mode="deny",
             host_restriction="allow_tools"),
    ]})
    grant = {"rules": '{"mail.mcp/bin/send":"x"}', "trusted_mcp": "{}"}
    assert restored_rules(channel, "mail.mcp", grant) == '{"mail.mcp/bin/read":"x"}'


def test_lost_activation_requires_matching_catalog(tmp_path):
    from minsh_server.storage import ApiKeyStore

    with enrolled_host(tmp_path) as (client, post, uid, endpoint, headers, hello):
        service = "one.mcp"
        before = dict(kind="mcp", path=service, rediscover=True, staged=True, revision="a"*64)
        candidate = dict(before, revision="b"*64)
        inventory = dict(os="linux", arch="amd64", resources=[before])
        updated = dict(inventory, resources=[candidate])
        with ThreadPoolExecutor(1) as pool:
            with client.websocket_connect(endpoint, headers=headers) as ws:
                ws.send_json(dict(hello, inventory=inventory))
                assert ws.receive_json()["type"] == "ready"
                task = pool.submit(post, "rediscover", id=uid, service=service)
                frame = ws.receive_json()
                ws.send_json(dict(type="rediscover_prepared", id=frame["id"], inventory=updated))
                assert ws.receive_json()["accepted"]
                # Disconnect between the durable decision and the client acknowledgement.
            assert task.result(5).status_code == 409
        store = ApiKeyStore(str(tmp_path / "db"))
        assert asyncio.run(store.pending_catalogs(uid)) == {service: (frame["id"], "b"*64)}
        cookies = client.cookies
    # Recreate the application and all channel state against the same database.
    app = create_app(Settings(database_path=str(tmp_path / "db")))
    with TestClient(app, base_url=ORIGIN, headers=HEADERS, cookies=cookies) as client:
        for view, expected in [(inventory, [service]), (updated, [])]:
            with client.websocket_connect(endpoint, headers=headers) as ws:
                ws.send_json(dict(hello, inventory=view))
                assert ws.receive_json()["type"] == "ready"
                assert client.get("/admin/state").json()["hosts"][0]["recovery"] == expected
        assert not asyncio.run(store.pending_catalogs(uid))
