import asyncio
import json
from pathlib import Path
from types import SimpleNamespace

import pytest

from minsh_server import router
from minsh_server.config import Settings
from minsh_server.main import create_app
from minsh_server.router import route
from tests.router_support import Grants, Socket


@pytest.mark.parametrize(
    ("line", "expected"),
    json.loads((Path(__file__).parents[1] / "client/testdata/routes.json").read_text()),
)
def test_shared_routes(line, expected):
    if expected is None:
        with pytest.raises(ValueError):
            route(line)
    else:
        assert route(line) == expected


def test_production_excludes_old_transports(tmp_path):
    app = create_app(Settings(database_path=str(tmp_path / "pilot.db")))
    paths = {r.path for r in app.routes}
    assert "/v1/tunnels/{tunnel_id}/ws" in paths
    for op in ["catalog", "poll", "response"]:
        assert "/v1/tunnels/{tunnel_id}/" + op not in paths


@pytest.mark.asyncio
async def test_root_listing_includes_current_status_and_grants(monkeypatch):
    principal = SimpleNamespace(key_id="one")
    monkeypatch.setattr(router, "current_principal", lambda: principal)
    keys = Grants()
    gateway = router.Router(keys, Settings(), {})
    listing = await gateway.invoke("ls -l /")
    assert listing.content[0].text.splitlines() == [
        "documentation read /AGENTS.md # MINSH shell guide",
        "host list /dev.host/ (offline) # Development host",
    ]
    assert listing.structuredContent["entries"][1]["online"] is False
    keys.active = False
    private = await gateway.invoke("tree /")
    assert private.content[0].text == "/AGENTS.md # MINSH shell guide"
    assert len(private.structuredContent["entries"]) == 1


@pytest.mark.asyncio
async def test_live_cache_revocation_and_late_message(monkeypatch, caplog):
    principal = SimpleNamespace(key_id="one")
    monkeypatch.setattr(router, "current_principal", lambda: principal)
    keys = Grants()
    active = {}
    gateway = router.Router(keys, Settings(max_device_in_flight=1), active)
    device = SimpleNamespace(id="link", connector_id="device", credential_generation=1)
    command = "ls /dev.host"

    async def connect():
        socket = Socket()
        active["link"] = SimpleNamespace(websocket=socket)
        serving = asyncio.create_task(
            gateway.serve(socket, device, SimpleNamespace(name="dev"))
        )
        assert (await socket.receive())["type"] == "ready"
        return socket, serving

    async def request(socket, tag=""):
        task = asyncio.create_task(gateway.invoke(command))
        msg = await socket.receive()
        assert msg["tag"] == tag
        return task, msg["id"]

    def reply(socket, id, answer):
        socket.incoming.put_nowait(
            {
                "id": id,
                "type": "result",
                "tag": "a" * 64,
                "result": {"content": [{"type": "text", "text": answer}]},
            }
        )

    a, old = await connect()
    task, id = await request(a)
    reply(a, id, "v1")
    assert (await task).content[0].text == "v1"
    task, id = await request(a, "a" * 64)
    assert (await gateway.invoke(command)).isError
    a.incoming.put_nowait({"type": "unchanged", "id": id, "tag": "a" * 64})
    assert (await task).content[0].text == "v1"
    principal.key_id = "two"
    task, id = await request(a)
    keys.active = False
    reply(a, id, "SECRET_SENTINEL")
    assert (await task).isError
    assert keys.counts[-1] == ("device", "denied")
    keys.active = True
    # A reply from a disappearing channel must also be withheld, but
    # should never inflate the permission denial count.
    task, id = await request(a)
    held = active.pop("link")
    reply(a, id, "SECRET_SENTINEL")
    result = await task
    assert result.isError and "Outcome unknown" in result.content[0].text
    assert "SECRET_SENTINEL" not in result.model_dump_json()
    assert keys.counts[-1] == ("device", "error")
    active["link"] = held
    principal.key_id = "one"
    task, id = await request(a, "a" * 64)
    b, new = await connect()
    assert (await task).isError
    reply(a, id, "SECRET_SENTINEL")
    await asyncio.wait_for(old, 2)
    task, id = await request(b)
    reply(b, id, "v2")
    assert (await task).content[0].text == "v2"
    b.incoming.put_nowait({"type": "invalidate", "version": "b" * 64})
    for _ in range(50):
        if not gateway.channels["link"].metadata:
            break
        await asyncio.sleep(0.01)
    assert not gateway.channels["link"].metadata
    b.incoming.put_nowait(None)
    await asyncio.wait_for(new, 2)
    assert (await gateway.invoke(command)).isError
    assert "SECRET_SENTINEL" not in caplog.text
    assert command not in caplog.text


@pytest.mark.asyncio
async def test_alias_collision_and_pre_grant_migration(tmp_path):
    import sqlite3

    from minsh_server.storage import ApiKeyStore, DeviceStore

    path = str(tmp_path / "pilot.db")
    store = ApiKeyStore(path)
    await DeviceStore(path).initialize()
    await store.initialize()
    meta, raw = await store.create("owner", "original")
    principal = await store.authenticate(raw)
    assert principal.key_id == meta.key_id
    assert await store.routes(principal) == {}
    first = await store.assign_alias("one", "devhost")
    second = await store.assign_alias("two", "devhost")
    assert first == "devhost.host" and second != first
    with sqlite3.connect(path) as db:
        db.execute("ALTER TABLE minsh_host_grants DROP COLUMN grant_id")
        db.execute("INSERT INTO minsh_host_grants(key_id,connector_id) VALUES(?,?)", (meta.key_id, "one"))
    await store.initialize()
    with sqlite3.connect(path) as db:
        grant = db.execute("SELECT grant_id FROM minsh_host_grants").fetchone()[0]
        assert grant
    await store.initialize()
    assert await store.authenticate(raw) == principal
    assert await store.assign_alias("two", "renamed") == second
    with sqlite3.connect(path) as db:
        assert db.execute("SELECT grant_id FROM minsh_host_grants").fetchall() == [
            (grant,)
        ]


@pytest.mark.asyncio
async def test_grep_operands_routing_and_projection(monkeypatch):
    mounts, paths = [], []
    cmd = "grep -Rih --include='*.md' 'two words' /dev.host/docs/*.md /dev.host/other"
    assert route(cmd, mount=mounts, target_path=paths) == "dev.host"
    assert mounts == ["docs", "other"] and paths == ["docs/*.md", "other"]
    paths.clear()
    assert route("grep /dev.host/docs '/other.host/literal'", target_path=paths) == "dev.host"
    assert paths == ["docs"]
    assert router.output_mode("grep /dev.host/docs '--json' 2>/dev/null")[1] is False
    assert router.output_mode(cmd + " --json 2>/dev/null") == (cmd, True)
    monkeypatch.setattr(router, "current_principal", lambda: SimpleNamespace(key_id="one"))
    socket = Socket()
    gateway = router.Router(Grants(), Settings(), {"link": SimpleNamespace(websocket=socket)})
    device = SimpleNamespace(id="link", connector_id="device", credential_generation=1)
    serving = asyncio.create_task(gateway.serve(socket, device, SimpleNamespace(name="dev")))
    try:
        assert (await socket.receive())["type"] == "ready"
        invalid = cmd + "; grep x /dev.host/docs /other.host/docs"
        result = await asyncio.wait_for(gateway.invoke(invalid, public=True), 2)
        assert result.isError and socket.sent.empty()
        for suffix, sent in [(" --json; echo done", cmd), (" --json;", cmd),
                             (" --json 2>/dev/null | head -c 100", cmd + " --json 2>/dev/null | head -c 100")]:
            task = asyncio.create_task(gateway.invoke(cmd + suffix, public=True))
            msg = await socket.receive()
            assert msg["command"] == sent
            socket.incoming.put_nowait({
                "id": msg["id"], "type": "result",
                "result": {"content": [{"type": "text", "text": "hit"}], "structuredContent": {"n": 1}},
            })
            result = await task
            assert not result.isError
            if "|" in suffix:
                assert result.content[0].text == "hit"
            else:
                assert json.loads(result.content[0].text)["n"] == 1
                if "done" in suffix:
                    assert result.content[-1].text == "done"
    finally:
        serving.cancel()
        await asyncio.gather(serving, return_exceptions=True)


@pytest.mark.asyncio
async def test_grep_usage_before_routing(monkeypatch):
    monkeypatch.setattr(
        router, "current_principal", lambda: SimpleNamespace(key_id="one")
    )
    gateway = router.Router(Grants(), Settings(), {})
    for line in (
        "grep -Z '^private.*value' /dev.host/docs",
        "nohup grep -E -n '^private'",
        "grep private docs",
    ):
        result = await gateway.invoke(line)
        assert result.isError
        hint = result.content[0].text
        assert "grep -E /NAME.host/docs" in hint and "line numbers" in hint
        assert "private" not in hint and "dev.host" not in hint


@pytest.mark.asyncio
async def test_os_path_hint_does_not_repeat_service_output(monkeypatch):
    monkeypatch.setattr(
        router, "current_principal", lambda: SimpleNamespace(key_id="one")
    )
    gateway = router.Router(Grants(), Settings(), {})
    for line in (
        "ls /home/private",
        "grep /home/private 'pattern'",
        "find /home/private",
    ):
        result = await gateway.invoke(line)
        assert result.isError
        hint = result.content[0].text
        assert "ls /NAME.host/" in hint and "OS paths" in hint
        assert "private" not in hint and "pattern" not in hint


@pytest.mark.asyncio
async def test_builtin_help_needs_no_host_and_matches_embedded_copy(monkeypatch):
    root = Path(__file__).parents[1]
    assert (root / "client/stdio/shell/shell_help.json").read_bytes() == (
        root / "src/minsh_server/shell_help.json"
    ).read_bytes()
    monkeypatch.setattr(
        router, "current_principal", lambda: SimpleNamespace(key_id="one")
    )
    gateway = router.Router(Grants(), Settings(), {})
    for topic, body in router.TOPICS.items():
        if topic == "guide":
            continue
        for line in (f"help {topic}", f"{topic} --help"):
            result = await gateway.invoke(line)
            assert not result.isError and result.content[0].text == body
    for line in (
        "help cat | wc -l",
        "help unknown",
        "help cat /dev.host",
        "nohup cat --help",
    ):
        assert (await gateway.invoke(line)).isError
    denied = await gateway.invoke("/dev.host/sample.mcp/bin/search --pattern private$")
    assert denied.isError and "single quotes" in denied.content[0].text
    assert "private" not in denied.content[0].text
    monkeypatch.setattr(
        router, "current_principal", lambda: SimpleNamespace(key_id=None)
    )
    assert (await gateway.invoke("help")).isError


def test_output_projection_preserves_cache_and_continuation():
    raw = router.CallToolResult(
        content=[router.TextContent(type="text", text="sample")],
        structuredContent={"truncated": True, "next_cursor": "more", "entries": [1]},
    )
    plain = router.public_result(raw, False)
    assert plain.structuredContent is None
    assert plain.content[0].text == "sample"
    assert json.loads(plain.content[1].text) == {"truncated": True, "next_cursor": "more"}
    full = router.public_result(raw, True)
    assert json.loads(full.content[0].text) == full.structuredContent == raw.structuredContent
    assert raw.content == [router.TextContent(type="text", text="sample")]
    assert router.public_result(router.fail(), True).isError


def test_output_mode_respects_quotes_and_pipelines():
    assert router.output_mode("cat /x --help --json") == ("cat /x --help", True)
    assert router.output_mode("ls / 2>/dev/null --json") == ("ls / 2>/dev/null", True)
    assert router.output_mode("ls / --json ") == ("ls /", True)
    assert router.output_mode("cat /x | head -1 --json") == ("cat /x | head -1", True)
    for line in ["cat /x | --json", "grep /x '--json'", r"grep /x word\ --json", "ls /"]:
        assert router.output_mode(line) == (line, False)


@pytest.mark.asyncio
async def test_restricted_grants_never_fall_back_to_old_client(monkeypatch):
    keys = Grants()
    rows = await keys.routes(None)
    rows["dev.host"]["rules"] = '{"docs":"lr"}'

    async def scoped(_):
        return rows

    monkeypatch.setattr(keys, "routes", scoped)
    monkeypatch.setattr(router, "current_principal", lambda: SimpleNamespace(key_id="one"))
    socket = Socket()
    gateway = router.Router(keys, Settings(), {"link": SimpleNamespace(websocket=socket)})
    gateway.channels["link"] = router.Channel(socket, 1)
    assert (await gateway.invoke("ls /dev.host")).isError
    assert socket.sent.empty()
    gateway.channels["link"].permissions = 1
    for mode in ("ask", "auto-x", "auto-ask"):
        rows["dev.host"]["rules"] = json.dumps({"svc.mcp/bin/show": mode})
        assert (await gateway.invoke("/dev.host/svc.mcp/bin/show")).isError
        assert socket.sent.empty()
    gateway.channels["link"].permissions = 2
    del rows["dev.host"]["rules"]
    assert (await gateway.invoke("ls /dev.host")).isError
    assert socket.sent.empty()


@pytest.mark.asyncio
@pytest.mark.parametrize("event", ["timeout", "disconnect", "revoked"])
async def test_pending_form_cannot_outlive_grant_or_connection(monkeypatch, event):
    keys, socket = Grants(), Socket()
    principal = SimpleNamespace(key_id="one")
    gateway = router.Router(keys, Settings(), {"link": SimpleNamespace(websocket=socket)})
    channel = router.Channel(socket, 1, permissions=2, elicitation=True)
    gateway.channels["link"] = channel
    done = asyncio.get_running_loop().create_future()
    started = asyncio.Event()
    stopped = asyncio.Event()

    async def dialog(message):
        started.set()
        try:
            if event == "revoked":
                keys.active = False
                return True
            await asyncio.Future()
        finally:
            stopped.set()

    if event == "timeout":
        monkeypatch.setattr(router, "FORM_TIMEOUT", 0.02)
    msg = {"challenge": "a" * 24, "target": "/dev.host/mail.mcp/bin/send", "background": True}
    task = asyncio.create_task(gateway._confirm(
        channel, principal, (await keys.routes(principal))["dev.host"], "dev.host",
        "caller", "token", msg, done, dialog,
    ))
    async with asyncio.timeout(2):
        await started.wait()
        if event == "disconnect":
            done.set_result(None)
        await task
        assert stopped.is_set()
        if event != "disconnect":
            assert (await socket.receive())["accepted"] is False
        assert socket.sent.empty()


def test_inventory_is_bounded_and_display_only():
    data = {"os": "darwin", "arch": "arm64", "resources": [
        {"path": "docs", "kind": "filesystem", "mode": "lr", "command": "private"},
        {"path": "svc.mcp", "kind": "mcp", "description": " x   y "},
        {"path": "svc.mcp/bin/show", "kind": "tool", "mode": "x", "available": True, "local_mode": "ask"},
        {"path": "svc.mcp/bin/read", "kind": "tool", "mode": "x", "local_mode": "invalid"},
    ]}
    data["resources"][1].update(discovery="auto", catalog="ready")
    data["resources"][2].update(description=" Read   messages ", command="private")
    rows = router.console_inventory(data)["resources"]
    assert rows[1]["catalog"] == "ready" and rows[2]["discovery"] == "auto"
    assert rows[2]["description"] == "Read messages" and "command" not in rows[2]
    assert rows[0] == {"path": "docs", "kind": "filesystem", "mode": "lr"}
    assert rows[1]["description"] == "x y"
    assert rows[2]["available"]
    assert rows[2]["local_mode"] == "ask" and "local_mode" not in rows[3]
    for bad in [None, [{"path": "../bad"}], data["resources"] * 180, [rows[2]]]:
        assert router.console_inventory({**data, "resources": bad}) is None


@pytest.mark.asyncio
async def test_agent_sequence(monkeypatch):
    monkeypatch.setattr(router, "current_principal", lambda: SimpleNamespace(key_id="one"))
    gateway = router.Router(Grants(), Settings(), {})
    line, as_json = router.output_mode(r"echo 'a;b'; echo ---; echo x\;y; cat /AGENTS.md --json")
    result = await gateway.invoke(line)
    assert as_json and not result.isError
    assert [b.text for b in result.content] == ["a;b", "---", "x;y", router.GUIDE]
    assert router.public_result(result, True).structuredContent["results"][2] == {"text": "x;y"}
    assert (await gateway.invoke("echo end;")).content[0].text == "end"
    for line in [";echo x", "echo a;;echo b", "echo a;echo 'bad", "echo x;" * 17]:
        assert (await gateway.invoke(line)).isError
    sent = []

    async def one(line, confirm, *, sequence):
        assert sequence
        sent.append(line)
        if len(sent) == 3:
            return router.fail()
        return router.CallToolResult(content=[router.TextContent(type="text", text="ok")])

    monkeypatch.setattr(gateway, "_single", one)
    result = await gateway.invoke("cat /dev.host/AGENTS.md; echo ---; cat /dev.host/codebase.mcp/AGENTS.md; echo ---; ls /dev.host/codebase.mcp/bin")
    assert result.isError and len(sent) == 3
    assert "Command 3 failed" in result.content[2].text
    sent.clear()
    result = await gateway.invoke("ls /dev.host; echo 'a;b'; ls /other.host | grep -i mcp;")
    assert sent == ["ls /dev.host", "echo 'a;b'", "ls /other.host | grep -i mcp"]


@pytest.mark.asyncio
@pytest.mark.parametrize("command", [
    """echo '{}' | /dev.host/one.mcp/bin/read""",
    "ls /dev.host/two.mcp /dev.host/one.mcp 2>/dev/null",
])
async def test_service_hold_waits_outside_slots_and_reloads_grant(monkeypatch, command):
    keys = Grants()
    monkeypatch.setattr(router, "current_principal", lambda: SimpleNamespace(key_id="one"))
    rows = await keys.routes(None)
    observed = asyncio.Event()

    async def current(_):
        observed.set()
        return rows

    monkeypatch.setattr(keys, "routes", current)
    socket = Socket()
    gateway = router.Router(keys, Settings(max_device_in_flight=1), {"link": SimpleNamespace(websocket=socket)})
    channel = gateway.channels["link"] = router.Channel(socket, 1, permissions=2)
    scope = ("device", "one.mcp")
    gate = gateway.holds[scope] = asyncio.Event()
    waiting = asyncio.create_task(gateway.invoke(command))
    await asyncio.wait_for(observed.wait(), 2)
    assert not waiting.done() and not channel.pending and socket.sent.empty()
    sibling = asyncio.create_task(gateway.invoke("ls /dev.host/two.mcp"))
    frame = await socket.receive()
    assert frame["held"] == ["one.mcp"]
    result = router.CallToolResult(content=[router.TextContent(type="text", text="ok")])
    channel.pending[frame["id"]].set_result((result, "", None, None))
    assert not (await sibling).isError
    rows["dev.host"] = dict(rows["dev.host"], grant_id="fresh", rules="{}")
    gateway.holds.pop(scope)
    gate.set()
    frame = await socket.receive()
    assert frame["command"] == command and frame["rules"] == {} and "held" not in frame
    channel.pending[frame["id"]].set_result((result, "", None, None))
    await waiting
    gateway.recovery["device"] = {"one.mcp": ("operation", "revision")}
    assert (await gateway.invoke(command)).isError
    assert socket.sent.empty()
