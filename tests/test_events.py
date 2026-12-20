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
