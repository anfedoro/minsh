"""Exercise the owner-only projection through real MCP and Playground requests."""

import asyncio
import json
import os

import pytest

from minsh_server import events, playground, shell_stats
from minsh_server.auth.owner import one, rows
from tests.owner_support import ORIGIN, post, setup
from tests.test_admin import console, state
from tests.test_playground import BASE, CONFIG, reply

URL = "/admin/events/shell"


async def report(client, calls):
    async with asyncio.timeout(5):
        while True:
            result = await client.get(URL)
            assert result.status_code == 200
            data = result.json()
            if sum(data["totals"].values()) >= calls:
                return data
            await asyncio.sleep(.02)


async def invoke(client, key, command, corrects=None):
    version = "2026-07-28"
    meta = {
        "io.modelcontextprotocol/protocolVersion": version,
        "io.modelcontextprotocol/clientInfo": {"name": "PRIVATE-client", "version": "1"},
        "io.modelcontextprotocol/clientCapabilities": {},
    }
    if corrects:
        meta[shell_stats.CORRECTS] = corrects
    response = await client.post("/mcp", headers={
        "Authorization": "Bearer " + key, "Mcp-Method": "tools/call", "Mcp-Name": "minsh",
        "MCP-Protocol-Version": version, "Accept": "application/json, text/event-stream",
    }, json={"jsonrpc": "2.0", "id": 1, "method": "tools/call",
             "params": {"_meta": meta, "name": "minsh", "arguments": {"command": command}}})
    return response.json()["result"]


@pytest.mark.asyncio
async def test_explicit_correction_is_single_use_and_scoped(tmp_path):
    path = str(tmp_path / "events.db")
    async with console(path) as (client, store):
        assert (await client.get(URL)).status_code == 401
        await setup(client, path)
        assert (await client.get(URL + "?day=PRIVATE")).status_code == 400
        key = (await post(client, "create-key", label="PRIVATE", hosts=[])).json()["key"]
        other = (await post(client, "create-key", label="other", hosts=[])).json()["key"]
        bad = "ls -Z /PRIVATE.host/PRIVATE"
        first = await invoke(client, key, bad)
        ref = first["_meta"][shell_stats.ERROR_ID]
        await invoke(client, other, "ls /", ref)
        await invoke(client, key, "help", ref)
        await invoke(client, key, "ls /", ref)
        await invoke(client, key, bad)
        await invoke(client, key, "ls /", ref)
        await invoke(client, key, "ls /")
        data = await report(client, 7)
        assert data["totals"] == {"mcp": 7, "playground": 0}
        assert data["groups"] == [{
            "source": "mcp", "verb": "ls", "category": "arguments",
            "model": "unknown", "effort": "unknown", "construct": "flag",
            "stage": "validation", "calls": 2, "total": 6,
            "corrected": 1, "failed": 0, "unknown": 1,
        }]
        assert not any(v in json.dumps(data) for v in (key, ref, "PRIVATE"))
        day = events.utc()[:10]
        assert (await client.get(URL + "?day=" + day)).json()["groups"] == data["groups"]
        assert not (await client.get(URL + "?day=2000-01-01")).json()["groups"]
        async with store.transaction() as db:
            saved = [tuple(row) for row in await rows(db, "SELECT * FROM minsh_shell_daily")]
            assert not any(v in repr(saved) for v in (key, ref, "PRIVATE"))
        cookies = client.cookies
    async with console(path) as (client, store):
        client.cookies.update(cookies)
        assert (await report(client, 7))["groups"] == data["groups"]
        async with store.transaction() as db:
            await db.execute("UPDATE minsh_shell_daily SET day=date('now','-7 days')")
            await events.Journal.prune(db)
            assert not await one(db, "SELECT 1 FROM minsh_shell_daily")
        await post(client, "logout")
        assert (await client.get(URL)).status_code == 401


@pytest.mark.asyncio
async def test_failed_and_expired_links(tmp_path, monkeypatch):
    path = str(tmp_path / "events.db")
    clock = [1]
    monkeypatch.setattr(shell_stats, "monotonic", lambda: clock[0])
    async with console(path) as (client, _):
        await setup(client, path)
        key = (await post(client, "create-key", label="one", hosts=[])).json()["key"]
        error = await invoke(client, key, "ls -Z /")
        second = await invoke(client, key, "ls -Z /", error["_meta"][shell_stats.ERROR_ID])
        clock[0] += 301
        await invoke(client, key, "ls /", second["_meta"][shell_stats.ERROR_ID])
        row, = (await report(client, 3))["groups"]
        assert (row["failed"], row["corrected"], row["unknown"]) == (1, 0, 1)


@pytest.mark.asyncio
async def test_playground_is_private_and_does_not_inflate_external_counts(tmp_path, monkeypatch):
    path = str(tmp_path / "events.db")
    commands = iter(["grep -Z PRIVATE /d.host/home", "grep /d.host/home PRIVATE 2>&1",
                     "grep 'PRIVATE", "grep PRIVATE //", "ls /", "PRIVATE ARG", "cat /d.host/PRIVATE"])

    async def provider(*args, body):
        cmd = next(commands, None)
        return reply(command=cmd) if cmd else reply(text="PRIVATE answer")

    monkeypatch.setattr(playground, "provider", provider)
    async with console(path) as (client, _):
        await setup(client, path)
        await post(client, "playground-save", base=BASE)
        run = dict(CONFIG, model="Muse-Glimmer-1.5-30B", effort="high", access={"hosts": []})
        response = await post(client, "playground-run", **run)
        replies = [e for line in response.text.splitlines() if (e := json.loads(line))["type"] == "reply"]
        assert [e["action"] for e in replies[:4]] == ["grep"] * 4
        assert all(e["stage"] == "validation" and not e["sent"] for e in replies[:4])
        data = await report(client, 7)
        assert data["totals"] == {"mcp": 0, "playground": 7}
        assert "PRIVATE" not in repr(data) and "d.host" not in repr(data)
        assert {r["construct"] for r in data["groups"] if r["verb"] == "grep"} == {
            "redirect", "quoting", "flag", "host_path",
        }
        assert all(r["model"] == run["model"] and r["effort"] == "high" for r in data["groups"])
        assert any(r["category"] == "access" and r["stage"] == "router" for r in data["groups"])
        assert not (await state(client))["monitor"]["daily"]
        assert not (await client.get("/admin/events?category=call")).json()["events"]
        commands = iter(["grep -Z PRIVATE"])
        await post(client, "playground-run", **dict(run, model="PRIVATE", effort="private"))
        key = (await post(client, "create-key", label="Test", hosts=[])).json()["key"]
        await invoke(client, key, "grep -Z PRIVATE")
        data = await report(client, 9)
        assert "private" not in repr(data).lower()
        assert {r["source"] for r in data["groups"] if r["model"] == "unknown"} == {"mcp", "playground"}


def test_only_stable_labels_cross_the_boundary():
    assert shell_stats.model_labels("user/PRIVATE", "high") == ("unknown", "high")
    assert shell_stats.model_labels("gpt-oss-20b", "PRIVATE") == ("gpt-oss-20b", "unknown")
    event = {"action": "PRIVATE", "sent": True, "returned": True}
    assert shell_stats.operation_stage(event, "denied") == "router"
    assert shell_stats.operation_stage(event, "interrupted") == "transport"
    for issue, expected in (("PRIVATE", ("execution", "client")), ("regexp", ("arguments", "client")),
                            ("grep_filter", ("arguments", "client")), ("incomplete_search", ("incomplete", "client")),
                            ("provider", ("execution", "provider")), ("unknown_outcome", ("unknown", "provider"))):
        item = shell_stats.sample("2026-12-29", event, "host_error", {"client_issue": issue}, None)
        assert "PRIVATE" not in repr(item)
        assert (item.category, item.stage) == expected


@pytest.mark.asyncio
async def test_shell_diagnostics_in_owner_console(tmp_path):
    pw = pytest.importorskip("playwright.async_api")
    path = str(tmp_path / "events.db")
    async with console(path) as (client, _), pw.async_playwright() as playwright:
        await setup(client, path)
        key = (await post(client, "create-key", label="test", hosts=[])).json()["key"]
        err = await invoke(client, key, "ls -Z /PRIVATE.host")
        await invoke(client, key, "ls /", err["_meta"][shell_stats.ERROR_ID])
        await invoke(client, key, "cat /PRIVATE.host/data")
        await report(client, 3)
        requests = []

        async def route(r):
            requests.append(r.request.url)
            response = await client.get(r.request.url)
            await r.fulfill(status=response.status_code, body=response.content,
                            content_type=response.headers["content-type"])

        browser = await playwright.chromium.launch(executable_path=os.getenv("MINSH_TEST_CHROMIUM"))
        page = await browser.new_page()
        page.set_default_timeout(5000)
        await page.route("**/*", route)
        await page.goto(ORIGIN + "/admin?section=events")
        await page.locator("#shell-stats summary").wait_for()
        assert not any(URL in url for url in requests)
        await page.locator("#shell-stats summary").click()
        rows_ui = page.locator(".shell-row")
        row = rows_ui.filter(has_text="Unsupported or repeated flag")
        for width in (1511, 390):
            await page.set_viewport_size({"width": width, "height": 850})
            text = await row.inner_text()
            for label in ("ls", "External MCP", "flag", "validation", "1 of 2 calls", "1 corrected"):
                assert label in text
            assert "PRIVATE" not in text and key not in text
            denied = await rows_ui.filter(has_text="Access denied").inner_text()
            assert "At the router" in denied and "1 of 1 call" in denied
            assert "PRIVATE" not in denied
            assert await row.evaluate("el => el.scrollWidth <= el.clientWidth")
            assert await page.locator(".shell-rows").evaluate("el => el.scrollHeight <= el.clientHeight")
        await page.locator("#event-day").select_option(index=2)
        await page.locator("#shell-groups").get_by_text("No unsuccessful", exact=False).wait_for()
        await browser.close()
