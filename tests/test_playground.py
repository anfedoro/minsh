"""One owner session, no external agent credentials or network calls."""

import asyncio
import json
import os
from types import SimpleNamespace

import httpx
import pytest
from mcp.types import CallToolResult, TextContent

from minsh_server import playground as pg
from minsh_server.config import Settings
from minsh_server.router import Channel, Router
from minsh_server.storage import ApiKeyStore, DeviceStore
from tests.enrollment_support import create_new_enrollment
from tests.owner_support import ORIGIN, approve, post, setup
from tests.router_support import Socket
from tests.test_admin import console, state

BASE = "http://127.0.0.1:8000/v1"
CONFIG = {"base": BASE, "model": "qwen", "prompt": "Run the test"}


def test_first_manual_catalog_is_pinned_without_losing_the_reply():
    service = {"path": "index.mcp", "kind": "mcp", "rediscover": True}
    tool = {"path": "index.mcp/bin/sample", "kind": "tool", "local_mode": "ask"}
    initial = {"resources": [service, tool]}
    ready = {
        "resources": [dict(service, revision="a" * 64), dict(tool, available=True)]
    }
    assert pg.same_catalog(initial, ready)
    assert not pg.same_catalog(ready, initial)
    assert not pg.same_catalog(
        ready, {"resources": [dict(service, revision="b" * 64), tool]}
    )
    for change in [
        {"available": False},
        {"local_mode": "allow"},
        {"local_mode": "deny"},
    ]:
        assert not pg.same_catalog(
            initial, {"resources": [service, dict(tool, **change)]}
        )


def reply(text=None, command=None):
    msg = {"role": "assistant", "content": text}
    if command:
        msg["tool_calls"] = [
            {
                "type": "function",
                "id": "call1",
                "function": {
                    "name": "minsh",
                    "arguments": json.dumps({"command": command}),
                },
            }
        ]
    return {
        "choices": [{"message": msg}],
        "usage": {"prompt_tokens": 40, "completion_tokens": 10},
    }


@pytest.mark.asyncio
async def test_model_picker_prefers_llama_presets_and_aliases(monkeypatch):
    def llama(model, aliases, source="cache"):
        return {
            "id": model,
            "aliases": aliases,
            "source": source,
            "owned_by": "llamacpp",
        }

    records = [
        llama("org/model:Q4", []),
        llama("org/model:Q8", [" ", None]),
        {"id": "vendor/remote", "owned_by": "vendor", "source": "cache"},
    ]

    async def provider(*args):
        return {"data": records}

    monkeypatch.setattr(pg, "provider", provider)
    assert [m["id"] for m in await pg.models(BASE, "")] == [r["id"] for r in records]
    records.extend(
        [
            llama("my-preset", [], "preset"),
            llama("org/Qwen:Q4", ["A longer name", "Qwen"]),
            llama("duplicate-1", ["same"]),
            llama("duplicate-2", ["same"]),
        ]
    )
    models = await pg.models(BASE, "")
    assert [(m["id"], m.get("label")) for m in models] == [
        ("vendor/remote", None),
        ("my-preset", None),
        ("org/Qwen:Q4", "Qwen"),
        ("duplicate-1", None),
        ("duplicate-2", None),
    ]


@pytest.mark.asyncio
async def test_saved_addresses_survive_restart(tmp_path):
    db = str(tmp_path / "owner.db")
    other = "https://models.example.org/api/v1"
    async with console(db) as (client, owners):
        await setup(client, db)
        assert (await state(client))["playground"] == []
        assert (
            await client.post("/admin/playground-save", json={"base": BASE})
        ).status_code == 403
        assert (
            await post(client, "playground-save", base=BASE, apiKey="secret")
        ).status_code == 400
        for url in (BASE + "/", BASE, other):
            assert (await post(client, "playground-save", base=url)).status_code == 200
        cookie = client.cookies[owners.cookie]
    async with console(db) as (client, owners):
        client.cookies.set(owners.cookie, cookie)
        assert (await state(client))["playground"] == [BASE, other]
        assert (await post(client, "playground-remove", base=BASE)).json()[
            "playground"
        ] == [other]
        assert (await post(client, "playground-run", **CONFIG)).status_code == 400
        await post(client, "playground-remove", base=other)
        assert (await state(client))["playground"] == []


@pytest.mark.asyncio
async def test_catalog_origin_and_capabilities(monkeypatch, tmp_path):
    db = str(tmp_path / "owner.db")
    async with console(db) as (client, _):
        for action in ("models", "props", "run", "confirm", "stop", "save", "remove"):
            assert (
                await post(client, "playground-" + action, **CONFIG)
            ).status_code == 401
        await setup(client, db)
        assert (
            await client.post("/admin/playground-run", json=CONFIG)
        ).status_code == 403
        assert (await state(client))["playground"] == []
        urls = []

        def respond(request):
            urls.append(str(request.url))
            assert request.headers["authorization"] == "Bearer temporary"
            if request.url.path == "/props":
                assert request.method == "GET" and not request.content
                assert request.url.params["model"] == "qwen"
                if request.url.params["autoload"] == "true":
                    assert request.extensions["timeout"]["read"] == 300
                return httpx.Response(
                    200,
                    json={
                        "chat_template_caps": {
                            "reasoning_effort_levels": [
                                "low",
                                "medium",
                                "xhigh",
                                "max",
                            ],
                            "reasoning_effort_rejected": ["max", "minimal"],
                        },
                        "chat_template": "private",
                    },
                )
            return httpx.Response(
                200,
                json={
                    "data": [
                        {
                            "id": "qwen",
                            "owned_by": "llamacpp",
                            "status": {"args": ["private"], "value": "loaded"},
                        },
                        {"id": "other"},
                    ]
                },
            )

        original = httpx.AsyncClient
        monkeypatch.setattr(
            pg.httpx,
            "AsyncClient",
            lambda **kw: original(transport=httpx.MockTransport(respond), **kw),
        )
        for bad in [
            "",
            "file:///tmp",
            "https://user:pass@example.org/v1",
            BASE + "?secret",
            BASE + "#token",
            "http://host:99999",
            "http://169.254.169.254",
            "http://bad host",
            [],
            None,
        ]:
            assert (await post(client, "playground-save", base=bad)).status_code == 400
            assert (
                await post(client, "playground-models", base=bad)
            ).status_code == 400
        assert not urls
        result = await post(client, "playground-models", base=BASE, apiKey="temporary")
        assert (await state(client))["playground"] == []
        assert result.json()["models"] == [
            {"id": "qwen", "loaded": True, "llama": True},
            {"id": "other", "loaded": False, "llama": False},
        ]
        result = await post(
            client, "playground-props", base=BASE, model="qwen", apiKey="temporary"
        )
        assert result.json() == {"levels": ["low", "medium", "xhigh"]}
        warm = {"base": BASE, "model": "qwen", "apiKey": "temporary", "autoload": True}
        assert (await post(client, "playground-props", **warm)).status_code == 400
        assert (await post(client, "playground-save", base=BASE)).status_code == 200
        result = await post(client, "playground-props", **warm)
        assert result.json() == {"levels": ["low", "medium", "xhigh"]}
        assert urls == [
            BASE + "/models",
            "http://127.0.0.1:8000/props?model=qwen&autoload=false",
            "http://127.0.0.1:8000/props?model=qwen&autoload=true",
        ]


@pytest.mark.asyncio
@pytest.mark.parametrize("effort", ["", "xhigh"])
async def test_agent_has_no_key_or_inherited_hosts(tmp_path, monkeypatch, effort):
    db = str(tmp_path / "db")
    bodies = []

    async def provider(base, key, *, body):
        assert base == BASE and key == "private"
        bodies.append(json.loads(json.dumps(body)))
        if len(bodies) == 1:
            return reply(command="ls /")
        return reply(text="Done")

    monkeypatch.setattr(pg, "provider", provider)
    async with console(db) as (client, _):
        await setup(client, db)
        await post(client, "playground-save", base=BASE)
        assert (
            await post(client, "playground-run", **CONFIG, hosts={"missing": {}})
        ).status_code == 409
        result = await post(
            client, "playground-run", **CONFIG, effort=effort, apiKey="private"
        )
        assert (
            result.status_code == 200 and result.headers["cache-control"] == "no-store"
        )
        assert "private" not in result.text
        events = [json.loads(line) for line in result.text.splitlines()]
        assert [e["type"] for e in events] == [
            "start",
            "usage",
            "call",
            "route",
            "reply",
            "usage",
            "answer",
        ]
        assert events[0]["hosts"] == [] and events[3]["host"] == "/"
        assert not events[4]["sent"] and events[4]["outcome"] == "success"
        assert events[-1]["text"] == "Done"
        assert not (await state(client))["keys"]
    assert bodies[1]["messages"][-1]["tool_call_id"] == "call1"
    assert "AGENTS.md" in bodies[1]["messages"][-1]["content"]
    for body in bodies:
        assert body.get("reasoning_effort") == (effort or None)
        assert ("reasoning_effort" in body) == bool(effort)
        assert [t["function"]["name"] for t in body["tools"]] == ["minsh"]


@pytest.mark.asyncio
@pytest.mark.parametrize("accepted", [False, True])
async def test_scoped_host_and_single_use_ask(tmp_path, monkeypatch, accepted):
    db = str(tmp_path / "db")
    store = DeviceStore(db)
    tool = "test.mcp/bin/lookup"
    endpoint = "/office.host/" + tool
    count = 0

    async def provider(base, key, *, body):
        nonlocal count
        count += 1
        return reply(command=endpoint) if count == 1 else reply(text="Finished")

    monkeypatch.setattr(pg, "provider", provider)
    async with console(db) as (client, owners):
        await setup(client, db)
        await post(client, "playground-save", base=BASE)
        cookie = client.cookies[owners.cookie]
        invite, _ = await create_new_enrollment(store)
        await approve(client, invite.user_code)
        host, _ = await store.issue_access_token(invite.device_code)
        keys = ApiKeyStore(db)
        await keys.assign_alias(host.connector_id, "office")
        socket = Socket()
        router = Router(
            keys, Settings(), {host.tunnel_id: SimpleNamespace(websocket=socket)}
        )
        channel = router.channels[host.tunnel_id] = Channel(
            socket,
            host.credential_generation,
            permissions=2,
            elicitation=True,
            inventory={
                "resources": [
                    {"path": "docs", "kind": "filesystem", "mode": "lrw"},
                    {
                        "path": tool,
                        "kind": "tool",
                        "local_mode": "ask",
                        "discovery": "auto",
                    },
                    {"path": "locked", "kind": "tool", "local_mode": "deny"},
                ]
            },
        )
        assert json.loads(pg.validated_rules(channel, {})) == {}
        for choices in [
            {"locked": "allow"},
            {"unknown": "allow"},
            {"docs": "allow"},
            None,
        ]:
            with pytest.raises(pg.HTTPException):
                pg.validated_rules(channel, choices)
        playground = pg.Playground(owners, router, {})
        data = dict(CONFIG, hosts={host.connector_id: {tool: "allow", "docs": "read"}})
        response = await playground.handle("playground-run", cookie, data)
        stream = response.body_iterator
        async with asyncio.timeout(6):
            async for line in stream:
                msg = json.loads(line)
                if msg["type"] == "start":
                    run = msg["run"]
                if msg["type"] == "sent":
                    frame = await socket.receive()
                    assert frame["type"] == "scoped_request"
                    assert frame["rules"] == {tool: "auto-ask", "docs": "lr"}
                    assert frame["elicitation"] and frame["command"] == endpoint
                    channel.prompts[frame["id"]].set_result(
                        {"challenge": "a" * 24, "target": endpoint, "background": False}
                    )
                if msg["type"] == "ask":
                    decision = {
                        "run": run,
                        "challenge": msg["challenge"],
                        "accepted": accepted,
                    }
                    with pytest.raises(pg.HTTPException):
                        await playground.handle(
                            "playground-confirm",
                            cookie,
                            {**decision, "challenge": "stale"},
                        )
                    await playground.handle("playground-confirm", cookie, decision)
                    with pytest.raises(pg.HTTPException):
                        await playground.handle("playground-confirm", cookie, decision)
                    sent = await socket.receive()
                    assert (
                        sent["accepted"] is accepted
                        and sent["caller"] == frame["caller"]
                    )
                    reply_msg = CallToolResult(
                        isError=not accepted,
                        content=[TextContent(type="text", text="OK")],
                    )
                    channel.pending[frame["id"]].set_result((reply_msg, "", "test.mcp", None))
                if msg["type"] == "reply":
                    assert msg["approval"] == ("accepted" if accepted else "declined")
                    assert msg["sent"] and msg["returned"] and msg["tool"] == "lookup"
        assert msg["type"] == "answer"
        assert not playground.active and not channel.prompts and not channel.pending
        assert not (await state(client))["keys"]


@pytest.mark.asyncio
async def test_stop_releases_run_and_cancels_provider(tmp_path, monkeypatch):
    db = str(tmp_path / "db")
    waiting, stopped = asyncio.Event(), asyncio.Event()

    async def provider(*args, **kwargs):
        waiting.set()
        try:
            await asyncio.Future()
        finally:
            stopped.set()

    monkeypatch.setattr(pg, "provider", provider)
    async with console(db) as (client, owners), asyncio.timeout(4):
        await setup(client, db)
        await post(client, "playground-save", base=BASE)
        cookie = client.cookies[owners.cookie]
        playground = pg.Playground(owners, Router(ApiKeyStore(db), Settings(), {}), {})
        stream = (
            await playground.handle("playground-run", cookie, CONFIG)
        ).body_iterator
        run = json.loads(await anext(stream))["run"]
        await waiting.wait()
        await playground.handle("playground-stop", cookie, {"run": run})
        await stopped.wait()
        assert await anext(stream, None) is None
        assert not playground.active


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "action,reason", [("logout", "expired"), ("playground-remove", "saved")]
)
async def test_access_revoked_during_model_request(
    tmp_path, monkeypatch, action, reason
):
    db = str(tmp_path / "db")
    async with console(db) as (client, owners):
        await setup(client, db)
        await post(client, "playground-save", base=BASE)
        cookie = client.cookies[owners.cookie]
        playground = pg.Playground(owners, Router(ApiKeyStore(db), Settings(), {}), {})

        async def provider(*args, **kwargs):
            await post(client, action, base=BASE)
            return reply(command="ls /")

        monkeypatch.setattr(pg, "provider", provider)
        stream = (
            await playground.handle("playground-run", cookie, CONFIG)
        ).body_iterator
        events = [json.loads(line) async for line in stream]
        assert [e["type"] for e in events] == ["start", "error"]
        assert reason in events[-1]["message"]


async def check_pane_sizes(page, width, height, chat=0.4, graph=0.4):
    await page.set_viewport_size({"width": width, "height": height})
    await page.wait_for_function(
        """([chat, graph]) => {
            const box = s => document.querySelector(s).getBoundingClientRect();
            const space = box("#pg-space");
            return Math.abs(box("#pg-chat").width / (space.width - box("#pg-width").width) - chat) < .01
                && Math.abs(box("#pg-map").height / (space.height - box("#pg-height").height) - graph) < .01
                && space.left - box("#sidebar").right < 35 && innerWidth - space.right < 35
                && innerHeight - box(".pg-log").bottom < 30
                && innerHeight - box("#pg-chat").bottom < 30
                && document.documentElement.scrollHeight <= innerHeight + 1
                && document.documentElement.scrollWidth <= innerWidth;
        }""",
        arg=[chat, graph],
    )


async def drag_divider(page, selector, dx, dy):
    box = await page.locator(selector).bounding_box()
    x, y = box["x"] + box["width"] / 2, box["y"] + box["height"] / 2
    await page.mouse.move(x, y)
    await page.mouse.down()
    await page.mouse.move(x + dx, y + dy, steps=4)
    await page.mouse.up()


@pytest.mark.asyncio
async def test_chat_history_only_accepts_text_pairs(tmp_path, monkeypatch):
    db = str(tmp_path / "owner.db")
    sent = []

    async def provider(base, key, *, body):
        sent.append(body["messages"])
        return reply(text="Done")

    monkeypatch.setattr(pg, "provider", provider)
    async with console(db) as (client, _):
        await setup(client, db)
        await post(client, "playground-save", base=BASE)
        for invalid in [
            None,
            {},
            [{"role": "system", "content": "test"}],
            [{"prompt": "test", "answer": "ok", "tool_calls": []}],
            [{"prompt": "test", "answer": 123}],
        ]:
            result = await post(client, "playground-run", **CONFIG, history=invalid)
            assert result.status_code == 400
        assert not sent
        history = [{"prompt": "First", "answer": "A" * 70000}]
        result = await post(client, "playground-run", **CONFIG, history=history)
        assert result.status_code == 200
        assert [m["role"] for m in sent[0]] == ["system", "user", "assistant", "user"]
        assert sent[0][2]["content"] == history[0]["answer"]
        assert (
            await post(client, "playground-save", base=BASE, history=history)
        ).status_code == 413


@pytest.mark.asyncio
async def test_playground_chat_resume_and_reset(tmp_path, monkeypatch):
    pw = pytest.importorskip("playwright.async_api")
    db = str(tmp_path / "owner.db")
    sent = []

    async def provider(base, key, *, body=None):
        if body is None:
            return {
                "data": [{"id": "demo", "reasoning_effort_levels": ["medium", "high"]}]
            }
        sent.append(body)
        return reply(text=f"Reply **{len(sent)}** <i>safe</i>")

    async def route(req):
        url = httpx.URL(req.request.url)
        if req.request.method == "POST":
            res = await post(
                client, url.path.split("/")[-1], **req.request.post_data_json
            )
        else:
            res = await client.get(str(url))
        await req.fulfill(
            status=res.status_code,
            body=res.content,
            content_type=res.headers["content-type"],
        )

    async def send(prompt):
        await page.locator("#pg-input").fill(prompt)
        await page.locator("#pg-send").click()
        await page.locator("#pg-continue").click()
        await page.locator("#pg-new:enabled").wait_for()
        assert "Completed" in await page.locator("#pg-status").inner_text()

    monkeypatch.setattr(pg, "provider", provider)
    async with pw.async_playwright() as playwright:
        browser = await playwright.chromium.launch(
            executable_path=os.getenv("MINSH_TEST_CHROMIUM")
        )
        page = await browser.new_page(viewport={"width": 1511, "height": 835})
        page.set_default_timeout(5000)
        await page.route("**/*", route)
        async with console(db) as (client, owners):
            await setup(client, db)
            await post(client, "playground-save", base=BASE)
            cookie = client.cookies[owners.cookie]
            await page.goto(ORIGIN + "/admin?section=playground")
            await page.locator("#pg-config").click()
            await page.locator("#pg-saved").select_option(BASE)
            await page.locator("#pg-list").click()
            await page.locator("#pg-model option[value=demo]").wait_for(
                state="attached"
            )
            await page.locator("#pg-apply").click()
            await page.locator("#pg-effort").select_option("high")
            await send("Find a project")
            await send("Describe it")
            assert [m["content"] for m in sent[-1]["messages"][1:]] == [
                "Find a project",
                "Reply **1** <i>safe</i>",
                "Describe it",
            ]
            assert "Find a project" not in await page.evaluate(
                "JSON.stringify(localStorage)"
            )
        async with console(db) as (client, owners):
            client.cookies.set(owners.cookie, cookie)
            await page.reload()
            await page.locator("#pg-history .pg-question").wait_for()
            assert await page.locator("#pg-current").text_content() == "demo"
            assert await page.locator("#pg-effort").input_value() == "high"
            assert not await page.locator("#pg-history i").count()
            assert (
                await page.locator("#pg-history .pg-reply strong").inner_text() == "1"
            )
            assert await page.locator("#pg-question").inner_text() == "Describe it"
            assert len(sent) == 2
            assert (
                "Test access reset" in await page.locator("#pg-selection").inner_text()
            )
            await page.locator("#pg-replay").click()
            await page.locator("#pg-continue").click()
            await page.locator("#pg-new:enabled").wait_for()
            assert sent[-1]["messages"] == sent[-2]["messages"]
            await send("Continue")
            assert len(sent[-1]["messages"]) == 6
            assert sent[-1]["messages"][-2]["content"] == "Reply **3** <i>safe</i>"
            await page.set_viewport_size({"width": 390, "height": 844})
            await page.get_by_role("button", name="New chat").click()
            assert not await page.locator("#pg-history").inner_text()
            assert not await page.locator("#pg-question").is_visible()
            assert not await page.evaluate(
                "sessionStorage.getItem('minsh.playground.chat')"
            )
            await page.reload()
            await page.locator("#pg-current").filter(has_text="demo").wait_for()
            await send("Start over")
            assert len(sent[-1]["messages"]) == 2
            assert sent[-1]["reasoning_effort"] == "high"
            await page.locator("#pg-config").click()
            await page.locator("#pg-base").fill("https://another.example.org/v1")
            await page.locator("#pg-add").click()
            await page.locator("#pg-remove").wait_for()
            await page.locator("#pg-secret").fill("temporary-secret")
            await page.locator("#pg-id").fill("another")
            await page.locator("#pg-apply").click()
            assert not await page.locator("#pg-question").is_visible()
            await send("Different provider")
            assert len(sent[-1]["messages"]) == 2
            storage = await page.evaluate(
                "JSON.stringify([localStorage, sessionStorage])"
            )
            assert "temporary-secret" not in storage and "Start over" not in storage
            await page.reload()
            await page.locator("#pg-current").filter(has_text="another").wait_for()
            await page.locator("#pg-input").fill("Needs key")
            await page.locator("#pg-send").click()
            await page.locator("#pg-settings").wait_for()
            assert not await page.locator("#pg-secret").input_value()
            assert len(sent) == 6
        await browser.close()


@pytest.mark.asyncio
async def test_playground_browser(tmp_path, monkeypatch):
    pw = pytest.importorskip("playwright.async_api")
    db = str(tmp_path / "db")
    requests = []

    async def provider(base, key, *, body=None, props=None, autoload=False):
        requests.append((props, body))
        if props:
            assert props == "qwen" and autoload and body is None
            return {
                "chat_template_caps": {
                    "reasoning_effort_levels": ["low", "medium", "xhigh"]
                }
            }
        if body:
            if len(body["messages"]) == 2:
                return reply(command="ls /")
            if len(body["messages"]) == 4:
                return reply(command="ls /devhost.host/home")
            if len(body["messages"]) == 6:
                return reply(command="ls /devhost.host/")
            if len(body["messages"]) == 8:
                return reply(command="help grep")
            return reply(text="<b>Plain text</b>")
        return {
            "data": [
                {
                    "id": "qwen",
                    "owned_by": "llamacpp",
                    "aliases": ["Qwen 27B"],
                    "status": {"value": "unloaded"},
                },
                {"id": "org/qwen:Q4", "owned_by": "llamacpp", "source": "cache"},
                {"id": "other"},
            ]
        }

    monkeypatch.setattr(pg, "provider", provider)
    async with console(db) as (client, _), pw.async_playwright() as playwright:
        await setup(client, db)
        browser = await playwright.chromium.launch(
            executable_path=os.getenv("MINSH_TEST_CHROMIUM")
        )
        page = await browser.new_page(viewport={"width": 1366, "height": 800})
        page.set_default_timeout(5000)
        errors = []
        page.on("pageerror", lambda e: errors.append(str(e)))

        async def route(req):
            url = httpx.URL(req.request.url)
            if req.request.method == "POST":
                res = await post(
                    client, url.path.split("/")[-1], **req.request.post_data_json
                )
            else:
                res = await client.get(str(url))
            await req.fulfill(
                status=res.status_code,
                body=res.content,
                content_type=res.headers["content-type"],
            )

        await page.route("**/*", route)
        await page.goto(ORIGIN + "/admin?section=playground")
        await page.locator("#pg-space").wait_for()
        await check_pane_sizes(page, 1511, 835)
        assert not await page.get_by_role("button", name="Examples").count()
        entry = page.locator("#pg-input")
        resize = page.locator("#pg-resize")
        initial = await entry.bounding_box()
        grip = await resize.bounding_box()
        assert grip["y"] <= initial["y"]
        assert grip["x"] > initial["x"] + initial["width"] - 30
        await drag_divider(page, "#pg-resize", 0, -80)
        expanded = await entry.bounding_box()
        assert expanded["height"] == pytest.approx(initial["height"] + 80, abs=2)
        assert expanded["y"] == pytest.approx(initial["y"] - 80, abs=2)
        await drag_divider(page, "#pg-resize", 0, 40)
        assert (await entry.bounding_box())["height"] == pytest.approx(
            initial["height"] + 40, abs=2
        )
        await resize.dblclick()
        assert (await entry.bounding_box())["height"] == pytest.approx(
            initial["height"], abs=1
        )
        await check_pane_sizes(page, 1918, 1143)
        box = await page.locator("#pg-space").bounding_box()
        await drag_divider(page, "#pg-width", box["width"] * 0.1, 0)
        await drag_divider(page, "#pg-height", 0, box["height"] * 0.15)
        await check_pane_sizes(page, 1918, 1143, 0.5, 0.55)
        await page.reload()
        await page.locator("#pg-space").wait_for()
        await check_pane_sizes(page, 1511, 835, 0.5, 0.55)
        await page.locator("#menu").click()
        await check_pane_sizes(page, 1511, 835, 0.5, 0.55)
        await page.locator("#pg-fold").click()
        assert not await page.locator("#pg-height").is_visible()
        await page.locator("#pg-fold").click()
        await check_pane_sizes(page, 1511, 835, 0.5, 0.55)
        await page.locator("#pg-width").dblclick()
        await page.locator("#pg-height").press("Enter")
        await check_pane_sizes(page, 1511, 835)
        await page.locator("#pg-config").click()
        address = page.locator("#pg-base")
        assert await address.input_value() == ""
        assert await page.locator("#pg-list").is_disabled()
        assert await page.locator("#pg-apply").is_disabled()
        assert not requests
        await address.fill(BASE + "/")
        await page.locator("#pg-add").click()
        await page.locator("#pg-remove").wait_for()
        assert not requests
        await page.reload()
        await page.locator("#pg-config").click()
        await page.locator("#pg-secret").fill("ephemeral")
        await page.locator("#pg-saved").select_option(BASE)
        assert await page.locator("#pg-secret").input_value() == ""
        assert await address.input_value() == BASE
        assert not requests
        await page.locator("#pg-list").click()
        await page.locator("#pg-model option[value=qwen]").wait_for(state="attached")
        assert await page.locator("#pg-model option").all_text_contents() == [
            "Qwen 27B",
            "other",
            "Enter a model ID…",
        ]
        assert requests == [(None, None)]
        # A late response must not apply the previous selection.
        release_props = asyncio.Event()

        async def hold_props(route):
            await release_props.wait()
            await route.fulfill(json={"levels": ["stale"]})

        await page.route("**/admin/playground-props", hold_props, times=1)
        async with page.expect_response("**/admin/playground-props") as response:
            await page.locator("#pg-apply").click()
            try:
                assert await page.locator("#pg-apply").is_disabled()
                assert "Loading model" in await page.locator("#pg-caps").inner_text()
                await page.locator("#pg-model").select_option("other")
            finally:
                release_props.set()
        await (await response.value).finished()
        assert await page.locator("#pg-settings").is_visible()
        await page.locator("#pg-model").select_option("qwen")
        await page.locator("#pg-apply").click()
        await page.locator("#pg-settings").wait_for(state="hidden")
        assert requests == [(None, None), ("qwen", None)]
        effort = page.get_by_role("combobox", name="Reasoning")
        assert await effort.locator("option").all_text_contents() == [
            "Default",
            "low",
            "medium",
            "xhigh",
        ]
        await effort.select_option("xhigh")
        await page.locator("#pg-config").click()
        await page.locator("#pg-model").select_option("other")
        await page.keyboard.press("Escape")
        assert await effort.input_value() == "xhigh"
        await page.locator("#pg-input").fill("Read the test root")
        assert await page.locator("#pg-selection").inner_text() == "No hosts selected"
        await page.locator("#pg-input").press("Enter")
        await page.locator("#pg-configure-access").click()
        await page.locator("#pg-settings").wait_for()
        assert not any(body for _, body in requests)
        await page.keyboard.press("Escape")
        assert await page.locator("#pg-input").input_value() == "Read the test root"
        await page.locator("#pg-send").click()
        await page.locator("#pg-continue").click()
        await page.locator("#pg-status").filter(has_text="Completed").wait_for()
        assert requests[-1][1]["reasoning_effort"] == "xhigh"
        assert requests[-1][1]["model"] == "qwen"
        assert await page.locator("#pg-current").text_content() == "Qwen 27B"
        assert await page.locator("#pg-level").text_content() == "xhigh"
        host = page.locator("#pg-targets [data-host]")
        assert await host.count() == 1
        assert await host.locator("strong").text_content() == "devhost.host"
        assert await host.locator("small").text_content() == "Not selected"
        assert await page.locator("#pg-request").text_content() == "help grep"
        assert await page.locator("#pg-via").text_content() == "Local"
        assert await page.locator("#pg-wires .pg-stop").count() == 0
        await host.click()
        assert await page.locator("#pg-request").text_content() == "ls /devhost.host/"
        assert await page.locator("#pg-wires .pg-stop").count() == 1
        assert await page.locator("#pg-via").text_content() == "Router denied"
        assert "Not sent" in await page.locator("#pg-phase").text_content()
        await page.locator('#pg-rows [data-call="0"]').click()
        assert await page.locator("#pg-wires .pg-stop").count() == 0
        assert await page.locator("#pg-via").text_content() == "Local"
        assert await host.count() == 1
        assert await page.locator("#pg-answer").text_content() == "<b>Plain text</b>"
        assert await page.locator("#pg-answer b").count() == 0
        await page.locator("#pg-export").click()
        assert "ls /" not in await page.locator("#pg-preview").text_content()
        await page.locator("#pg-full").check()
        export = json.loads(await page.locator("#pg-preview").text_content())
        assert export["access"] == []
        assert export["calls"][0]["command"] == "ls /"
        assert export["calls"][0]["stage"] == "local"
        assert export["calls"][1]["stage"] == "router"
        assert (
            export["calls"][1]["reason"]
            == "Host not selected in Playground Test access"
        )
        await page.keyboard.press("Escape")
        await page.evaluate("""() => {
            for (const id of ["pg-answer", "pg-response"]) {
                document.getElementById(id).textContent = "Long line\\n".repeat(150);
            }
        }""")
        for width, height in [(1511, 835), (1918, 1143)]:
            await check_pane_sizes(page, width, height)
            for selector in [".pg-messages", "#pg-detail"]:
                assert await page.locator(selector).evaluate(
                    "e => e.scrollHeight > e.clientHeight"
                )
            assert await page.locator("#pg-send").evaluate(
                "e => e.getBoundingClientRect().bottom < innerHeight"
            )
        await page.set_viewport_size({"width": 390, "height": 844})
        assert not await page.locator(".pg-divider:visible").count()
        for tab in ["chat", "map", "log"]:
            await page.locator(f'[data-pg="{tab}"]').click()
            assert await page.evaluate("document.body.scrollWidth <= innerWidth")
        await page.locator('[data-pg="chat"]').click()
        await effort.select_option("")
        await page.locator("#pg-replay").click()
        await page.locator("#pg-continue").click()
        await page.locator("#pg-status").filter(has_text="Completed").wait_for()
        assert "reasoning_effort" not in requests[-1][1]

        # Stop must work from the composer even before the first stream event.
        async def hold_request(route):
            await release.wait()
            await route.abort()

        await page.route("**/admin/playground-run", hold_request)
        send = page.locator("#pg-send")
        for theme, width in [("light", 1511), ("dark", 390)]:
            await page.set_viewport_size({"width": width, "height": 844})
            await page.emulate_media(color_scheme=theme)
            release = asyncio.Event()
            await entry.fill("Wait for a response")
            bounds = await send.bounding_box()
            assert bounds["width"] == bounds["height"]
            assert await send.evaluate("b => getComputedStyle(b).borderRadius") == "50%"
            color = await send.evaluate("b => getComputedStyle(b).backgroundColor")
            assert await send.locator("svg").is_visible()
            await send.click()
            await page.locator("#pg-continue").click()
            try:
                await page.locator('#pg-send[aria-label="Stop"]').wait_for()
                assert await send.bounding_box() == bounds
                assert (
                    await send.evaluate("b => getComputedStyle(b).backgroundColor")
                    == color
                )
                assert not await send.text_content()
                assert not await send.locator("svg").is_visible()
                assert await send.evaluate("""b => {
                    const square = getComputedStyle(b, "::before");
                    return square.width === square.height && square.backgroundColor === "rgb(255, 255, 255)";
                }""")
                await send.click()
                await page.locator("#pg-status").filter(has_text="Stopped").wait_for()
                assert await send.locator("svg").is_visible()
                assert await send.get_attribute("aria-label") == "Run prompt"
                assert await entry.is_enabled()
            finally:
                release.set()
        await page.unroute("**/admin/playground-run", hold_request)
        await page.locator("#pg-config").click()
        await page.locator("#pg-model").select_option("other")
        await page.locator("#pg-apply").click()
        assert await effort.is_disabled()
        assert await effort.locator("option").all_text_contents() == ["Default"]
        await page.locator("#pg-config").click()
        assert await page.locator("#pg-settings").evaluate(
            "e => e.scrollWidth <= e.clientWidth"
        )
        page.on("dialog", lambda dialog: dialog.accept())
        await page.locator("#pg-remove").click()
        await page.locator("#pg-add").wait_for()
        assert await address.input_value() == ""
        assert (await state(client))["playground"] == []
        assert await page.locator("#pg-apply").is_disabled()
        assert not errors
        await browser.close()


@pytest.mark.asyncio
async def test_playground_matches_router_and_explains_unselected_hosts(
    tmp_path, monkeypatch
):
    from minsh_server import router as gateway
    from minsh_server.models import Principal

    db = str(tmp_path / "owner.db")
    commands = iter(
        ["ls /; ls /devhost.host/home; echo skipped", "ls /other.host/", "cat relative"]
    )
    messages = []

    async def provider(*args, body):
        messages.append(body["messages"][-1]["content"])
        command = next(commands, None)
        return reply(command=command) if command else reply(text="Done")

    monkeypatch.setattr(pg, "provider", provider)
    async with console(db) as (client, _):
        await setup(client, db)
        await post(client, "playground-save", base=BASE)
        response = await post(client, "playground-run", **CONFIG, access={"hosts": []})
        events = [json.loads(line) for line in response.text.splitlines()]
        results = [e for e in events if e["type"] == "reply"]
        assert [e["stage"] for e in results] == [
            "local",
            "router",
            "router",
            "validation",
        ]
        assert not any(e["sent"] for e in results)
        assert events[0]["access"] == []
        assert messages[1].startswith("Error: ") and "Sequence stopped" in messages[1]
        assert "skipped" not in messages[1]
        assert "Host not selected in Playground Test access" in messages[1]
        assert "Host not selected in Playground Test access" in messages[2]
        assert "Invalid command or host path" in messages[3]
        monkeypatch.setattr(
            gateway,
            "current_principal",
            lambda: Principal(id="owner", key_id="external"),
        )
        external = Router(ApiKeyStore(db), Settings(), {})
        denied = await external.invoke("ls /devhost.host/home", public=True)
        assert denied.content[0].text == "Object unavailable or access denied"


@pytest.mark.asyncio
async def test_playground_access_diagnostics_and_dispatch(tmp_path, monkeypatch):
    db = str(tmp_path / "owner.db")
    async with console(db) as (client, owners):
        await setup(client, db)
        await post(client, "playground-save", base=BASE)
        cookie = client.cookies[owners.cookie]
        store = DeviceStore(db)
        invite, _ = await create_new_enrollment(store)
        await approve(client, invite.user_code)
        host, _ = await store.issue_access_token(invite.device_code)
        cid = host.connector_id
        keys = ApiKeyStore(db)
        await keys.assign_alias(cid, "office")
        socket = Socket()
        router = Router(
            keys, Settings(), {host.tunnel_id: SimpleNamespace(websocket=socket)}
        )
        channel = router.channels[host.tunnel_id] = Channel(
            socket,
            host.credential_generation,
            permissions=2,
            elicitation=True,
            inventory={
                "resources": [
                    {"kind": "filesystem", "path": "home", "mode": "lrs"},
                    {"kind": "rule", "path": "home/hidden", "mode": "l"},
                    {
                        "kind": "mcp",
                        "path": "a.mcp",
                        "discovery": "auto",
                        "provider_id": "a" * 64,
                    },
                    {
                        "kind": "tool",
                        "path": "a.mcp/bin/test",
                        "discovery": "auto",
                        "risk": "safe",
                        "local_mode": "ask",
                    },
                ]
            },
        )
        playground = pg.Playground(owners, router, {})
        access = {"hosts": [cid], "rules": {cid: {"home": "lr", "home/private": ""}}}
        with pytest.raises(pg.HTTPException):
            await playground.handle(
                "playground-run", cookie, dict(CONFIG, access={"hosts": [cid]})
            )

        commands = iter(
            [
                "cat /office.host/home/private/file",
                "cat /office.host/home/hidden/file",
                "cat /office.host/home/missing",
                "ls /office.host/home",
            ]
        )
        responses = []

        async def provider(*args, body):
            responses.append(body["messages"][-1]["content"])
            command = next(commands, None)
            return reply(command=command) if command else reply(text="Done")

        monkeypatch.setattr(pg, "provider", provider)
        response = await playground.handle(
            "playground-run", cookie, dict(CONFIG, access=access)
        )
        results = []
        async for line in response.body_iterator:
            event = json.loads(line)
            if event["type"] == "start":
                assert event["access"][0]["resources"] == [
                    {"path": "home", "operations": ["list", "read"]},
                    {"path": "home/hidden", "operations": ["list"]},
                    {"path": "home/private", "operations": []},
                ]
                assert cid not in line and "a.mcp" not in line
            if event["type"] == "sent":
                frame = await socket.receive()
                assert (
                    frame["type"] == "scoped_request"
                    and frame["rules"] == access["rules"][cid]
                )
                failure = len(results) < 3
                result = CallToolResult(
                    isError=failure,
                    content=[
                        TextContent(
                            type="text",
                            text="object unavailable or access denied"
                            if failure
                            else "ok",
                        )
                    ],
                )
                channel.pending[frame["id"]].set_result((result, "", None, None))
            if event["type"] == "reply":
                assert (
                    event["stage"] == "client" and event["sent"] and event["returned"]
                )
                results.append(event)
        assert [e["outcome"] for e in results] == [
            "denied",
            "denied",
            "host_error",
            "success",
        ]
        assert responses[1:] == [
            "Error: Resource not permitted by Playground Test access",
            "Error: Operation denied by host policy",
            "Error: object unavailable or access denied",
            "ok",
        ]
        defaults = {
            "hosts": [cid],
            "rules": {},
            "full_access": [cid],
            "trusted_hosts": [cid],
            "trusted_mcp": {cid: {"a.mcp": "a" * 64}},
        }
        commands = iter(["ls /office.host/"])
        response = await playground.handle(
            "playground-run", cookie, dict(CONFIG, access=defaults)
        )
        async for line in response.body_iterator:
            event = json.loads(line)
            if event["type"] == "start":
                assert "a" * 64 not in line
                assert event["access"][0]["resources"][-1] == {
                    "path": "a.mcp/bin/test",
                    "operations": ["ask"],
                }
            if event["type"] == "sent":
                frame = await socket.receive()
                assert frame["type"] == "request" and "rules" not in frame
                assert (
                    frame["trusted_mcp"] == defaults["trusted_mcp"][cid]
                    and frame["elicitation"]
                )
                channel.pending[frame["id"]].set_result(
                    (CallToolResult(content=[]), "", None, None)
                )

        router.channels.clear()
        commands = iter(["ls /office.host/"])
        response = await playground.handle(
            "playground-run", cookie, dict(CONFIG, access=access)
        )
        events = [json.loads(line) async for line in response.body_iterator]
        offline = next(e for e in events if e["type"] == "reply")
        assert offline["reason"] == "Host offline" and offline["stage"] == "router"
        assert not offline["sent"] and not (await state(client))["keys"]


@pytest.mark.asyncio
async def test_playground_selected_scope_and_private_exports(tmp_path):
    pw = pytest.importorskip("playwright.async_api")
    db = str(tmp_path / "owner.db")
    secret = "temporary-provider-value"
    sent = []
    host = {
        "id": "private-id",
        "usage": {},
        "alias": "office.host",
        "status": "ACTIVE",
        "online": True,
        "tool_modes": True,
        "scoped": True,
        "elicitation": True,
        "inventory": {
            "resources": [
                {"kind": "filesystem", "path": "home", "mode": "lrs"},
                {
                    "kind": "mcp",
                    "path": "a.mcp",
                    "discovery": "auto",
                    "provider_id": "a" * 64,
                },
                {
                    "kind": "tool",
                    "path": "a.mcp/bin/test",
                    "mode": "x",
                    "local_mode": "ask",
                    "discovery": "auto",
                    "risk": "safe",
                },
            ]
        },
    }
    access = [
        {
            "host": "office.host",
            "mode": "custom",
            "resources": [{"path": "home", "operations": ["read"]}],
        }
    ]

    async def route(req):
        url = httpx.URL(req.request.url)
        if url.path == "/admin/state":
            return await req.fulfill(json={**await state(client), "hosts": [host]})
        if url.path == "/admin/playground-models":
            return await req.fulfill(
                json={"models": [{"id": "demo", "label": "Demo", "levels": ["high"]}]}
            )
        if url.path == "/admin/playground-run":
            sent.append(req.request.post_data_json)
            events = [
                {
                    "type": "start",
                    "run": "demo-id",
                    "hosts": ["office.host"],
                    "access": access,
                }
            ]
            for i, status in enumerate(["success", "denied"]):
                events.extend(
                    [
                        {
                            "type": "call",
                            "command": "cat /office.host/home/test --token secret123",
                            "timestamp": 0,
                        },
                        {
                            "type": "route",
                            "id": str(i),
                            "action": "cat",
                            "host": "office.host",
                        },
                        {"type": "sent", "id": str(i)},
                        {
                            "type": "reply",
                            "outcome": status,
                            "sent": True,
                            "returned": True,
                            "stage": "client",
                            "reason": "Operation denied by host policy" if i else None,
                            "response": "Authorization: Bearer hidden-value"
                            if not i
                            else "Operation denied by host policy",
                            "private": "never-include",
                        },
                    ]
                )
            events.append(
                {"type": "answer", "text": "Done " + secret + " minshk_example_raw"}
            )
            return await req.fulfill(
                body="".join(json.dumps(e) + "\n" for e in events),
                content_type="application/x-ndjson",
            )
        res = await client.get(str(url))
        await req.fulfill(
            status=res.status_code,
            body=res.content,
            content_type=res.headers["content-type"],
        )

    async with console(db) as (client, _), pw.async_playwright() as playwright:
        await setup(client, db)
        await post(client, "playground-save", base=BASE)
        browser = await playwright.chromium.launch(
            executable_path=os.getenv("MINSH_TEST_CHROMIUM")
        )
        page = await browser.new_page(viewport={"width": 1511, "height": 835})
        page.set_default_timeout(5000)
        await page.route("**/*", route)
        await page.goto(ORIGIN + "/admin?section=playground")
        await page.locator("#pg-config").click()
        await page.locator("#pg-saved").select_option(BASE)
        await page.locator("#pg-secret").fill(secret)
        await page.locator("#pg-list").click()
        await page.locator("#pg-model option[value=demo]").wait_for(state="attached")
        host_box = page.locator('#pg-hosts input[name="test-hosts"]')
        await host_box.check()
        await (
            page.locator("#pg-hosts").get_by_label("Custom access", exact=True).check()
        )
        assert (
            await page.locator("#pg-hosts")
            .get_by_label("Read", exact=True)
            .is_checked()
        )
        await page.set_viewport_size({"width": 390, "height": 844})
        assert await page.locator("#pg-settings").evaluate(
            "d => d.scrollWidth <= d.clientWidth"
        )
        await page.set_viewport_size({"width": 1511, "height": 835})
        for bit in ["List", "Search"]:
            await page.locator("#pg-hosts").get_by_label(bit, exact=True).uncheck()
        await page.locator("#pg-apply").click()
        await page.locator("#pg-selection").filter(has_text="office.host").wait_for()
        await page.locator("#pg-input").fill("Test password=private-value")
        await page.locator("#pg-send").click()
        await page.locator("#pg-status").filter(has_text="Completed").wait_for()
        assert sent[0]["access"]["rules"] == {"private-id": {"home": "r"}}
        assert sent[0]["access"]["full_access"] == []
        assert "Client denied" in await page.locator("#pg-targets").inner_text()
        assert "Client replied" in await page.locator("#pg-rows").inner_text()
        await page.locator('#pg-rows [data-call="0"]').click()
        assert "Client replied" in await page.locator("#pg-targets").inner_text()
        await page.locator("#pg-edit-access").click()
        await host_box.uncheck()
        await page.locator("#pg-apply").click()
        await (
            page.locator("#pg-selection")
            .filter(has_text="No hosts selected")
            .wait_for()
        )
        await page.locator("#pg-export").click()
        anonymous = await page.locator("#pg-preview").text_content()
        assert "office.host" not in anonymous and "access" not in json.loads(anonymous)
        await page.locator("#pg-full").check()
        raw = await page.locator("#pg-preview").text_content()
        for value in (
            secret,
            BASE,
            "private-id",
            "secret123",
            "minshk_",
            "hidden-value",
            "private-value",
            "never-include",
        ):
            assert value not in raw
        full = json.loads(raw)
        assert full["access"] == access
        assert full["calls"][1]["reason"] == "Operation denied by host policy"
        await page.keyboard.press("Escape")
        await page.locator("#pg-edit-access").click()
        await host_box.check()
        await (
            page.locator("#pg-hosts")
            .get_by_label("Default service settings", exact=True)
            .check()
        )
        await page.locator("#pg-apply").click()
        await page.locator("#pg-selection").filter(has_text="office.host").wait_for()
        await page.reload()
        await (
            page.locator("#pg-selection")
            .filter(has_text="Test access reset")
            .wait_for()
        )
        await page.locator("#pg-edit-access").click()
        assert not await host_box.is_checked()
        await browser.close()


@pytest.mark.asyncio
async def test_playground_does_not_limit_calls_or_background_commands(
    tmp_path, monkeypatch
):
    db = str(tmp_path / "owner.db")

    async def provider(*args, body):
        if len(body["messages"]) > 2:
            return reply(text="Done")
        result = reply(command="ls /")
        calls = result["choices"][0]["message"]["tool_calls"]
        for i in range(1, 66):
            command = "help" if i < 65 else "nohup cat /office.host/home/test"
            calls.append(
                {
                    **reply(command=command)["choices"][0]["message"]["tool_calls"][0],
                    "id": f"test{i}",
                }
            )
        return result

    monkeypatch.setattr(pg, "provider", provider)
    async with console(db) as (client, _):
        await setup(client, db)
        await post(client, "playground-save", base=BASE)
        response = await post(client, "playground-run", **CONFIG, access={"hosts": []})
        events = [json.loads(line) for line in response.text.splitlines()]
        results = [e for e in events if e["type"] == "reply"]
        assert len(results) == 66 and events[-1]["type"] == "answer"
        assert results[-1]["reason"] == "Host not selected in Playground Test access"
