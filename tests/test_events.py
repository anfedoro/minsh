"""Owner-only monitoring on isolated databases and simulated host channels."""

import asyncio
import json
from types import SimpleNamespace

import pytest

from minsh_server import events, router
from minsh_server.auth.owner import OwnerStore, one
from minsh_server.config import Settings
from minsh_server.events import Journal
from minsh_server.storage import ApiKeyStore, DeviceStore
from tests.owner_support import post, setup
from tests.router_support import Grants, Socket
from tests.test_admin import console, state


@pytest.mark.asyncio
async def test_auth_totals_session_and_restart(tmp_path):
    path = str(tmp_path / "demo.db")
    async with console(path) as (client, store):
        for endpoint in ("events", "stream"):
            assert (await client.get("/admin/" + endpoint)).status_code == 401
        await setup(client, path)
        for name in ("", "Bearer NOT_A_KEY", "Bearer NOT_A_KEY"):
            assert (await client.get("/mcp", headers={"Authorization": name})).status_code == 401
        for _ in range(50):
            await asyncio.sleep(.02)
            data = (await client.get("/admin/events?category=auth")).json()
            if sum(e["count"] for e in data["events"]) == 2:
                break
        assert sum(e["count"] for e in data["events"]) == 2
        assert "NOT_A_KEY" not in json.dumps(data)
        assert all(set(r) == {"kind", "time", "reason", "count"} for r in data["events"])
        assert (await client.get("/admin/events?category=call")).json()["events"] == []
        cookies = client.cookies
    async with console(path) as (client, _):
        client.cookies.update(cookies)
        daily = (await state(client))["monitor"]["daily"]
        assert sum(d["auth"] for d in daily.values()) == 2
        await post(client, "logout")
        assert (await client.get("/admin/events")).status_code == 401


class TestGrants(Grants):
    __test__ = False

    async def routes(self, principal):
        rows = await super().routes(principal)
        rows["dev.host"]["trust_forms"] = 1
        return rows

    async def count_denied(self, principal, name):
        return None

    async def count_service(self, *args):
        pass


@pytest.mark.asyncio
async def test_out_of_order_calls_safe_projection_and_ask(monkeypatch, tmp_path):
    path = str(tmp_path / "calls.db")
    store = OwnerStore(path, "http://localhost:3600")
    await DeviceStore(path).initialize()
    await ApiKeyStore(path).initialize()
    await store.initialize()
    async with store.transaction() as db:
        owner = (await one(db, "SELECT principal FROM minsh_owner"))[0]
    principal = SimpleNamespace(id=owner, key_id="one")
    monkeypatch.setattr(router, "current_principal", lambda: principal)
    socket = Socket()
    gateway = router.Router(TestGrants(), Settings(), {"link": SimpleNamespace(websocket=socket)})
    journal = gateway.journal = Journal(store)
    queue, other = asyncio.Queue(128), asyncio.Queue(128)
    journal.listeners.update({queue: owner, other: "other"})
    device = SimpleNamespace(id="link", connector_id="device", credential_generation=1)
    inventory = {"os": "linux", "arch": "amd64", "resources": [
        {"kind": "mcp", "path": "demo.mcp"},
        {"kind": "tool", "path": "demo.mcp/bin/read", "mode": "x"}]}

    def reply(frame, error=False):
        socket.incoming.put_nowait({"type": "result", "id": frame["id"],
            "service": "demo.mcp" if not error else "PRIVATE",
            "result": {"isError": error, "content": [{"type": "text", "text": "PRIVATE"}]}})

    async def request(line, confirm=None):
        task = asyncio.create_task(gateway.invoke(line, confirm))
        return task, await socket.receive()

    async with journal.running(), asyncio.timeout(6):
        serve = asyncio.create_task(gateway.serve(
            socket, device, SimpleNamespace(name="dev"), permissions=2,
            inventory=inventory, elicitation=True))
        assert (await socket.receive())["type"] == "ready"
        a, first = await request("cat /dev.host/PRIVATE")
        b, second = await request("/dev.host/demo.mcp/bin/read --value PRIVATE")
        reply(second)
        assert not (await b).isError
        reply(first)
        assert not (await a).isError
        c, third = await request("/dev.host/demo.mcp/bin/read", lambda _: asyncio.sleep(0, True))
        socket.incoming.put_nowait({"id": third["id"], "type": "approval",
            "challenge": "a" * 24, "target": "/dev.host/demo.mcp/bin/read", "background": False})
        assert (await socket.receive())["accepted"]
        reply(third)
        assert not (await c).isError
        assert (await gateway.invoke("ls /PRIVATE.host")).isError
        d, fourth = await request("ls /dev.host")
        reply(fourth, True)
        assert (await d).isError
        socket.incoming.put_nowait(None)
        await serve
        await journal.pending.join()
        assert other.empty()
        frames = [queue.get_nowait() for _ in range(queue.qsize())]
        sent = [r for r in frames if r["stage"] == "sent"]
        done = [r for r in frames if r["stage"] == "finished"]
        assert [r["id"] for r in done[:2]] == [sent[1]["id"], sent[0]["id"]]
        assert done[0]["tool"] == "read"
        assert done[2]["approval"] == "accepted"
        assert not done[3]["sent"] and not done[3]["host"]
        assert "PRIVATE" not in json.dumps(frames)
        async with store.transaction(write=False) as db:
            page = await journal.history(db, owner, "", "call", "", 0)
            assert len(page["events"]) == 5
            assert "PRIVATE" not in json.dumps(page)
            assert len((await journal.history(db, owner, "", "call", "error", 0))["events"]) == 1
            assert not (await journal.history(db, "other", "", "", "", 0))["events"]
            daily = (await journal.summary(db, owner, events.utc()[:10]))["daily"]
            assert sum(r.get("success", 0) for r in daily.values()) == 3
            assert sum(r.get("denied", 0) for r in daily.values()) == 1
            assert sum(r.get("error", 0) for r in daily.values()) == 1


@pytest.mark.asyncio
async def test_retention_and_overflow(tmp_path, monkeypatch):
    store = OwnerStore(str(tmp_path / "bounded.db"), "http://localhost:3600")
    await store.initialize()
    journal = Journal(store)
    monkeypatch.setattr(events, "MAX_ROWS", 2)
    async with journal.running():
        async with store.transaction() as db:
            await db.execute("INSERT INTO minsh_events VALUES('p','2000-01-01','call','','{}')")
            await db.execute("INSERT INTO minsh_activity VALUES('p','2000-01-01','error',1)")
            await journal.prune(db)
            assert not await one(db, "SELECT 1 FROM minsh_events")
            assert not await one(db, "SELECT 1 FROM minsh_activity")
            for n in range(3):
                await db.execute("INSERT INTO minsh_events VALUES('p',?,'call','',?)",
                                 (events.utc(), str(n)))
            await journal.prune(db)
            assert (await one(db, "SELECT count(*) FROM minsh_events"))[0] == 2
        queue = asyncio.Queue(2)
        journal.listeners[queue] = "p"
        for n in range(3):
            journal.publish("p", {"id": n}, "received")
        assert queue.get_nowait() == {"stage": "gap"}
        assert queue.get_nowait()["id"] == 2


@pytest.mark.asyncio
async def test_protocol_discovery_errors_and_calls_are_separate(tmp_path):
    path = str(tmp_path / "protocol.db")
    async with console(path) as (client, store):
        await setup(client, path)
        raw = (await post(client, "create-key", label="Test", hosts=[])).json()["key"]
        version = "2026-07-28"
        meta = {
            "io.modelcontextprotocol/protocolVersion": version,
            "io.modelcontextprotocol/clientInfo": {"name": "PRIVATE", "version": "1"},
            "io.modelcontextprotocol/clientCapabilities": {},
        }

        async def send(url, method, **extra):
            headers = {"Authorization": "Bearer " + raw, "Mcp-Method": method,
                       "MCP-Protocol-Version": version, "Accept": "application/json, text/event-stream"}
            if method == "tools/call":
                headers["Mcp-Name"] = "minsh"
            return await client.post(url, headers=headers, json={
                "jsonrpc": "2.0", "id": "PRIVATE", "method": method,
                "params": {"_meta": meta, **extra},
            })

        for url in ("/", "/mcp"):
            for name in ("server/discover", "tools/list"):
                result = (await send(url, name)).json()["result"]
                assert result["cacheScope"] == "private" and result["ttlMs"] == 0
            call = await send(url, "tools/call", name="minsh", arguments={"command": "ls /"})
            assert not call.json()["result"]["isError"]
        assert (await send("/", "PRIVATE")).status_code == 404
        assert (await send("/mcp", "tools/call", name="minsh", arguments={})).status_code == 400
        for _ in range(60):
            await asyncio.sleep(.02)
            daily = (await state(client))["monitor"]["daily"]
            if sum(d.get("protocol_error", 0) for d in daily.values()) == 2:
                break
        for name, count in (("protocol_success", 4), ("protocol_error", 2), ("success", 2)):
            assert sum(day.get(name, 0) for day in daily.values()) == count
        protocol = (await client.get("/admin/events?category=protocol")).json()["events"]
        assert len(protocol) == 6 and all(not row["sent"] for row in protocol)
        assert "PRIVATE" not in json.dumps(protocol) and raw not in json.dumps(protocol)
        errors = (await client.get("/admin/events?category=protocol&outcome=error")).json()["events"]
        assert sorted(row["http"] for row in errors) == [400, 404]
        assert not (await client.get("/admin/events?category=call&outcome=error")).json()["events"]


def test_protocol_error_envelopes():
    from minsh_server.elicitation import rpc_error

    assert rpc_error(b'{"jsonrpc":"2.0","id":9,"error":{"code":-32602}}')
    assert rpc_error(b'event: message\r\ndata: {"id":9,"error":{"code":-32602}}\r\n\r\n')
    assert not rpc_error(b'{"id":9,"result":{"isError":true,"structuredContent":{"error":"x"}}}')
    assert not rpc_error(b'not JSON')


@pytest.mark.asyncio
async def test_scoped_recording_from_console_to_http_call(tmp_path):
    from tests.enrollment_support import create_new_enrollment
    from tests.owner_support import approve

    path = str(tmp_path / "capture.db")
    devices = DeviceStore(path)
    async with console(path) as (client, store):
        pair = {"id": "unknown", "host": "unknown"}
        for action in ("logging", "request-detail"):
            assert (await post(client, action, **pair)).status_code == 401
        assert (await client.get("/admin/events/history?key=a&host=b")).status_code == 401
        await setup(client, path)
        assert (await post(client, "logging", **pair, mode="debug")).status_code == 404
        hosts = []
        for name in ("alpha", "beta"):
            invite, _ = await create_new_enrollment(devices)
            await approve(client, invite.user_code)
            host, _ = await devices.issue_access_token(invite.device_code)
            await ApiKeyStore(path).assign_alias(host.connector_id, name)
            hosts.append(host.connector_id)
        keys = {}
        for label in ("one", "two"):
            keys[label] = (await post(client, "create-key", label=label, hosts=hosts)).json()["key"]
        ids = {key["label"]: key["id"] for key in (await state(client))["keys"]}
        pair = {"id": ids["one"], "host": hosts[0]}
        assert (await post(client, "logging", **pair)).json()["mode"] == "standard"
        assert (await post(client, "logging", **pair, mode="other")).status_code == 400
        assert (await client.post("/admin/logging", json={**pair, "mode":"debug"})).status_code == 403
        version = "2026-07-28"

        async def invoke(label, name):
            cmd = f"cat /{name}.host/PRIVATE --json"
            response = await client.post("/mcp", headers={
                "Authorization": "Bearer " + keys[label], "Mcp-Method": "tools/call",
                "Mcp-Name": "minsh", "MCP-Protocol-Version": version,
                "Accept": "application/json, text/event-stream"
            }, json={"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {
                "_meta": {"io.modelcontextprotocol/protocolVersion": version,
                          "io.modelcontextprotocol/clientInfo": {"name": "admin", "version":"1"},
                          "io.modelcontextprotocol/clientCapabilities": {}},
                "name": "minsh", "arguments": {"command": cmd}}})
            result = response.json()["result"]
            assert result["content"][0]["text"] == "Host offline"

        await invoke("one", "alpha")
        assert (await post(client, "logging", **pair, mode="errors")).json()["mode"] == "errors"
        await invoke("two", "alpha")
        await invoke("one", "beta")
        await invoke("one", "alpha")
        assert (await post(client, "logging", **pair, mode="standard")).json()["count"] == 1
        await invoke("one", "alpha")
        for _ in range(60):
            page = (await client.get("/admin/events?category=call")).json()
            if len(page["events"]) == 5:
                break
            await asyncio.sleep(.02)
        assert "PRIVATE" not in json.dumps(page)
        assert sum("capture" in r for r in page["events"]) == 1
        history = (await client.get("/admin/events/history", params={"key":pair["id"], "host":pair["host"]})).json()
        assert len(history["events"]) == 3 and "PRIVATE" not in json.dumps(history)
        row = history["events"][1]
        assert row["capture"] == "errors"
        detail = await post(client, "request-detail", **pair, request=row["id"])
        assert detail.headers["cache-control"] == "no-store"
        data = detail.json()["detail"]
        assert data["command"] == "cat /alpha.host/PRIVATE --json"
        assert json.loads(data["response"])["content"][0]["text"] == "Host offline"
        for other in (dict(pair, id=ids["two"]), dict(pair, host=hosts[1])):
            assert (await post(client, "request-detail", **other, request=row["id"])).json()["detail"] is None
        assert (await post(client, "logging", **pair, mode="clear")).json()["count"] == 0
        assert (await post(client, "request-detail", **pair, request=row["id"])).json()["detail"] is None
        await post(client, "logging", **pair, mode="debug")
        await invoke("one", "alpha")
        assert (await post(client, "logging", **pair)).json()["count"] == 1
        assert (await post(client, "grant-hosts", id=ids["one"], hosts=[])).status_code == 200
        assert (await post(client, "logging", **pair)).status_code == 404
        assert (await post(client, "grant-hosts", id=ids["one"], hosts=hosts)).status_code == 200
        assert (await post(client, "logging", **pair)).json() == {"mode":"standard", "remaining":0, "count":0}
        assert "PRIVATE" not in json.dumps(await state(client))
        async with store.transaction(write=False) as db:
            assert not await one(db, "SELECT 1 FROM minsh_events WHERE event LIKE '%PRIVATE%'")


@pytest.mark.asyncio
async def test_debug_projection_and_expiry(monkeypatch):
    from time import monotonic
    from minsh_server import diagnostics

    principal = SimpleNamespace(id="owner", key_id="one")
    monkeypatch.setattr(router, "current_principal", lambda: principal)
    gateway = router.Router(TestGrants(), Settings(), {})
    journal = gateway.journal = Journal(None)
    scope = diagnostics.Scope("owner", "one", "device", "grant")
    capture = journal.diagnostics
    socket = Socket()
    gateway.active = {"link": SimpleNamespace(websocket=socket)}
    device = SimpleNamespace(id="link", connector_id="device", credential_generation=1)
    serve = asyncio.create_task(gateway.serve(socket, device, SimpleNamespace(name="dev")))
    try:
        assert (await socket.receive())["type"] == "ready"

        assert journal.pending.get_nowait()["kind"] == "connection"

        async def call(command, error=False):
            task = asyncio.create_task(gateway.invoke(command, public=True))
            frame = await socket.receive()
            socket.incoming.put_nowait({"type": "result", "id": frame["id"],
                "result": {"isError": error, "content": [{"type":"text", "text":"PRIVATE"}],
                           "structuredContent": {"value":"PRIVATE"}}})
            result = await task
            event = journal.pending.get_nowait()
            assert "PRIVATE" not in json.dumps(event)
            return result, capture.read(scope, event["id"])

        capture.configure(scope, "errors")
        assert (await call("ls /dev.host"))[1] is None
        assert (await call("ls /dev.host", True))[1]
        capture.configure(scope, "debug")
        for command in ["ls /dev.host", "ls /dev.host --json"]:
            result, detail = await call(command)
            assert detail["command"] == command
            assert json.loads(detail["response"]) == result.model_dump(mode="json", by_alias=True, exclude_none=True)
        _, item = await call("cat /dev.host/PRIVATE; echo OTHER")
        assert "OTHER" not in str(item)
        assert "sequence" in journal.pending.get_nowait()
        monkeypatch.setattr(diagnostics, "FIELD_BYTES", 12)
        monkeypatch.setattr(diagnostics, "MAX_DETAILS", 1)
        _, item = await call("cat /dev.host/PRIVATE")
        assert item["truncated"] and len(capture.details) == 1
        before = monotonic()
        capture.configure(scope, "clear")
        capture.configure(scope, "debug")
        capture.record(scope, before, {"id":"early", "outcome":"error"}, "private", router.fail())
        assert not capture.details
        monkeypatch.setattr(diagnostics, "CAPTURE_SECONDS", .05)
        monkeypatch.setattr(diagnostics, "RETENTION_SECONDS", .12)
        capture.configure(scope, "debug")
        capture.record(scope, monotonic(), {"id":"a", "outcome":"denied"}, "x", router.fail())
        assert capture.read(scope, "a")
        await asyncio.sleep(.075)
        assert capture.status(scope)["mode"] == "standard"
        await asyncio.sleep(.10)
        assert not capture.details and not capture.modes and not capture.size
    finally:
        socket.incoming.put_nowait(None)
        await serve
        capture.close()
