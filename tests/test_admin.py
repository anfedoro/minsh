"""Owner setup, recovery and access revocation with isolated SQLite databases."""

import asyncio
import json
import os
import sqlite3
from contextlib import asynccontextmanager

import httpx
import pytest
from fastapi.testclient import TestClient

from minsh_server.auth.owner import OwnerError, OwnerStore
from minsh_server.config import Settings
from minsh_server.main import create_app
from minsh_server.models import DeviceMetadata, EnrollmentMode
from minsh_server.storage import ApiKeyStore, DeviceStore
from tests.enrollment_support import create_new_enrollment
from tests.owner_support import (
    HEADERS,
    ORIGIN,
    Authenticator,
    approve,
    finish,
    post,
    setup,
)


@asynccontextmanager
async def console(path):
    app = create_app(Settings(database_path=path))
    async with (
        app.router.lifespan_context(app),
        httpx.AsyncClient(
            transport=httpx.ASGITransport(app=app), base_url=ORIGIN
        ) as client,
    ):
        yield client, OwnerStore(path, ORIGIN)


async def start(client, purpose="login", **data):
    response = await post(client, "begin", purpose=purpose, **data)
    assert response.status_code == 200, response.text
    return response.json()


async def state(client):
    return (await client.get("/admin/state")).json()


@pytest.mark.asyncio
async def test_root_navigation_preserves_mcp_transport(tmp_path):
    async with console(str(tmp_path / "db")) as (client, _):
        html = {"Accept": "text/html,application/xhtml+xml,*/*;q=0.8"}
        response = await client.get("/", headers={**html, "Sec-Fetch-Mode": "navigate"})
        assert response.status_code == 303
        assert response.headers["location"] == "/admin"
        assert response.headers["cache-control"] == "no-store"
        assert (await client.get("/", headers=html)).status_code == 303
        for path, target in [("/device", "hosts"), ("/account/api-keys", "keys")]:
            assert (await client.get(path)).headers["location"] == "/admin?section=" + target
        for url, method, headers in [
            ("/mcp", "GET", html),
            ("/", "POST", html),
            ("/", "DELETE", html),
            ("/", "GET", {}),
            ("/", "GET", {"Accept": "text/html;q=0"}),
            ("/", "GET", {"Accept": "text/html,text/event-stream"}),
            ("/", "GET", {**html, "Sec-Fetch-Mode": "cors"}),
            ("/", "GET", {**html, "Authorization": "Bearer retired"}),
            ("/", "GET", {**html, "Mcp-Session-Id": "test"}),
            ("/", "GET", {**html, "Mcp-Protocol-Version": "2025-11-25"}),
        ]:
            response = await client.request(method, url, headers=headers)
            assert response.status_code == 401
            assert response.headers["www-authenticate"] == "Bearer"


@pytest.mark.asyncio
async def test_custom_starts_from_service_defaults(tmp_path):
    """Run with Playwright and its Chromium, or set MINSH_TEST_CHROMIUM."""
    pw = pytest.importorskip("playwright.async_api")
    path = str(tmp_path / "db")
    async with console(path) as (client, _), pw.async_playwright() as playwright:
        await setup(client, path)
        data = await state(client)
        resources = [
            dict(kind="filesystem", path="home", mode="lrsip"),
            dict(kind="mcp", path="test.mcp", discovery="auto", catalog="ready",
                 rediscover=True, provider_id="a"*64),
        ]
        for risk in ("safe", "unsafe", "harmful", "unknown"):
            resources.append(dict(kind="tool", discovery="auto", risk=risk,
                                  path="test.mcp/bin/" + risk, local_mode="allow"))
        resources.extend([
            dict(kind="tool", path="test.mcp/bin/private", discovery="auto", risk="safe",
                 local_mode="deny", host_restriction="tool_modes", available=True),
            dict(kind="mcp", path="mail.mcp", rediscover=True),
            dict(kind="tool", path="mail.mcp/bin/send", local_mode="deny",
                 host_restriction="allow_tools", available=True),
        ])
        data["hosts"] = [dict(id="host", name="demo.host", online=True, scoped=True,
                              status="ACTIVE", usage={}, tool_modes=True, elicitation=True,
                              inventory=dict(os="linux", arch="amd64", resources=resources))]
        data["keys"] = [dict(id="key", label="Test", hosts=["host"], rules={}, trusted_hosts=[])]
        saved = []
        restored = []

        async def route(r):
            url = httpx.URL(r.request.url)
            if url.path == "/admin/state":
                await r.fulfill(json=data)
            elif url.path == "/admin/grant-hosts":
                saved.append(r.request.post_data_json)
                data["keys"][0].update(saved[-1])
                await r.fulfill(json={})
            elif url.path == "/admin/restore-service":
                restored.append(r.request.post_data_json)
                await r.fulfill(json={})
            else:
                asset = await client.get(url.path)
                await r.fulfill(body=asset.content, content_type=asset.headers["content-type"])

        browser = await playwright.chromium.launch(executable_path=os.getenv("MINSH_TEST_CHROMIUM"))
        page = await browser.new_page(viewport={"width": 390, "height": 850})
        page.set_default_timeout(5000)
        await page.route("**/*", route)
        await page.goto(ORIGIN + "/admin?section=keys")
        key = page.locator("#key-list")
        await key.get_by_text("Test", exact=True).click()
        await key.get_by_label("Trust test.mcp for this key").check()
        await key.get_by_text("1 allowed · 1 ask · 3 denied").wait_for()
        await key.get_by_role("radio", name="Custom access").check()
        await key.locator(".discovered summary").click()
        for tool, reason in [("test.mcp/bin/private", "tool_modes"), ("mail.mcp/bin/send", "allow_tools")]:
            lock = key.get_by_role("button", name="About host restriction for " + tool)
            await lock.click()
            await key.get_by_role("tooltip").filter(has_text=reason).wait_for()
            await page.keyboard.press("Escape")
            assert not await key.get_by_label("Key permission for " + tool).count()
        assert await key.locator(".discovered select").evaluate_all(
            "items => items.map(e => e.selectedOptions[0].textContent)"
        ) == ["Default · Allow", "Default · Ask", "Deny", "Deny"]
        await key.locator(".discovered select").first.select_option("deny")
        await key.get_by_text("Save access").click()
        await page.get_by_text("Host access updated.").wait_for()
        assert saved[0]["rules"] == {"host": {"home": "lrsip", "test.mcp/bin/unsafe": "auto-unsafe"}}
        assert saved[0]["trusted_mcp"] == {"host": {"test.mcp": "a"*64}}
        await key.get_by_text("0 allowed · 1 ask · 4 denied").wait_for()
        await key.locator(".discovered summary").click()
        reset = key.get_by_role("button", name="Restore defaults for test.mcp on demo.host")
        warnings = []
        async def cancel_reset(dialog):
            warnings.append(dialog.message)
            await dialog.dismiss()

        page.once("dialog", cancel_reset)
        await reset.click()
        assert "safe · Deny → Allow" in warnings[0] and "all keys" in warnings[0]
        assert not restored
        page.once("dialog", lambda dialog: dialog.accept())
        await reset.click()
        await page.get_by_text("Defaults restored for", exact=False).wait_for()
        assert len(bytes.fromhex(restored[0].pop("operation"))) == 16
        assert restored == [{"key": "key", "id": "host", "service": "test.mcp"}]
        assert len(saved) == 1
        # A host restriction can arrive after this key already had a grant.
        data["keys"][0]["rules"]["host"]["mail.mcp/bin/send"] = "x"
        await page.reload()
        await key.get_by_text("Test", exact=True).click()
        await key.get_by_label("Remove saved Allow").check()
        await key.get_by_text("Save access").click()
        await page.get_by_text("Host access updated.").wait_for()
        assert saved[-1]["rules"] == {"host": {"home": "lrsip", "test.mcp/bin/unsafe": "auto-unsafe"}}
        await page.goto(ORIGIN + "/admin?section=hosts")
        hosts = page.locator("#host-list")
        assert await hosts.locator(".mount-heading:visible").count() == 3
        assert not await hosts.locator(".mount[open]").count()
        await hosts.locator(".mount-heading").filter(has_text="test.mcp").click()
        await hosts.locator(".mount-heading").filter(has_text="mail.mcp").click()
        assert await hosts.locator(".mount[open]").count() == 2
        assert await hosts.get_by_role("button", name="Rediscover").count() == 2
        assert await page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        lock = hosts.get_by_role("button", name="About host restriction for mail.mcp/bin/send")
        await lock.hover()
        await hosts.get_by_role("tooltip").filter(has_text="allow_tools").wait_for()
        await page.keyboard.press("Escape")
        await lock.focus()
        await hosts.get_by_role("tooltip").filter(has_text="allow_tools").wait_for()
        await browser.close()


@pytest.mark.asyncio
async def test_manual_update_follows_available_release(tmp_path):
    pw = pytest.importorskip("playwright.async_api")
    path = str(tmp_path / "db")
    async with console(path) as (client, _), pw.async_playwright() as playwright:
        await setup(client, path)
        data = await state(client)
        current = dict(version="0.3.5", target="0.3.5", status="current")
        available = dict(version="0.3.4", target="0.3.5", status="available")
        data["hosts"] = [
            dict(id=name, name=name, online=True, status="ACTIVE", usage={}, client=version,
                 inventory=dict(os="linux", arch="amd64", resources=[]))
            for name, version in [("archive", current), ("office", dict(version="0.3.4", status="idle"))]
        ]

        async def route(r):
            url = httpx.URL(r.request.url)
            if url.path == "/admin/state":
                await r.fulfill(json=data)
            elif url.path == "/admin/check-client":
                await r.fulfill(json=available)
            elif url.path == "/admin/update-client":
                await r.fulfill(json={**available, "status": "install"})
            else:
                asset = await client.get(url.path)
                await r.fulfill(body=asset.content, content_type=asset.headers["content-type"])

        browser = await playwright.chromium.launch(executable_path=os.getenv("MINSH_TEST_CHROMIUM"))
        page = await browser.new_page(viewport={"width": 390, "height": 850})
        page.set_default_timeout(5000)
        await page.route("**/*", route)
        await page.goto(ORIGIN + "/admin?section=hosts")
        hosts = page.locator("#host-list")
        await hosts.get_by_text("Up to date.").wait_for()
        assert not await hosts.get_by_role("button", name="Manual update").count()
        office = hosts.locator(".host-card").filter(has_text="office")
        bar = office.locator(".client-update")
        await bar.get_by_text("Check for updates").click()
        manual = bar.get_by_role("button", name="Manual update")
        await manual.click()
        await bar.locator(".manual-update code").wait_for()
        assert await page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        page.once("dialog", lambda dialog: dialog.accept())
        await bar.get_by_text("Update to 0.3.5").click()
        await bar.get_by_text("Cannot replace the client.", exact=False).wait_for()
        assert await manual.is_visible() and await manual.get_attribute("aria-expanded") == "false"
        assert not await hosts.locator(".manual-update").count()
        data["hosts"][1]["client"] = current
        await page.reload()
        await office.get_by_text("Up to date.").wait_for()
        assert not await manual.is_visible()
        await browser.close()


@pytest.mark.asyncio
async def test_event_map_uses_recorded_route(tmp_path):
    pw = pytest.importorskip("playwright.async_api")
    path = str(tmp_path / "db")
    async with console(path) as (client, _), pw.async_playwright() as playwright:
        await setup(client, path)
        data = await state(client)
        data["hosts"] = [
            dict(id=name, name=name + ".host", online=True, status="ACTIVE", usage={},
                 inventory=dict(os="linux", arch="amd64", resources=[]))
            for name in ("office", "archive")
        ]
        data["keys"] = [
            dict(id=key, label=key, hosts=["office", "archive"], trusted_hosts=[], rules={})
            for key in ("Default", "Invoice review")
        ]
        row = dict(kind="call", time=data["today"] + "T13:31:00.123+00:00", key="Invoice review",
                   host="archive", action="tool", sent=True, returned=True, reason="host_error",
                   duration=20, outcome="error", id="5ac237cd2afb35cb0d91cf78cfe8690e")
        stream, reads, changes = [], [], []
        details = False

        async def route(r):
            url = httpx.URL(r.request.url)
            if url.path == "/admin/state":
                await r.fulfill(json=data)
            elif url.path == "/admin/events":
                await r.fulfill(json={"events": [row], "more": True})
            elif url.path == "/admin/events/history":
                assert url.params["key"] == row["key"] and url.params["host"] == row["host"]
                def sibling(index):
                    return dict(row, capture=None, approval=None, id=str(index), action="ls", outcome="success", reason="success",
                                time=data["today"] + f"T13:31:{index:02}.000+00:00", service="", tool="")
                await r.fulfill(json={"events": [sibling(i) for i in range(25)] + [row, sibling(26)]})
            elif url.path == "/admin/request-detail":
                reads.append(r.request.post_data_json)
                await r.fulfill(json={"detail": dict(command="/archive.host/mail.mcp/bin/search --query invoice",
                    response='{"isError":true,"content":[{"type":"text","text":"Unknown mailbox <private>"}]}',
                    remaining=2500) if details else None})
            elif url.path == "/admin/logging":
                args = r.request.post_data_json
                if "mode" in args:
                    changes.append(args)
                await r.fulfill(json={"mode":args.get("mode","standard"), "remaining":900, "count":int(details)})
            elif url.path == "/admin/stream":
                stream.append(url)
                frames = [dict(row, stage=stage) for stage in ("received", "sent", "finished")]
                await r.fulfill(body="data: " + json.dumps(frames) + "\n\n", content_type="text/event-stream")
            else:
                asset = await client.get(url.path)
                await r.fulfill(body=asset.content, content_type=asset.headers["content-type"])

        browser = await playwright.chromium.launch(executable_path=os.getenv("MINSH_TEST_CHROMIUM"))
        page = await browser.new_page(viewport={"width": 1366, "height": 800})
        page.set_default_timeout(5000)
        await page.route("**/*", route)
        await page.goto(ORIGIN + "/admin?section=events")
        await page.locator("#event-result").select_option("error")
        await page.locator("#older").click()
        await page.locator("#range").get_by_text("51").wait_for()
        await page.locator(".record summary").click()
        show = page.get_by_role("button", name="Show on map")
        await show.click()
        panel = page.locator("#recorded-route")
        assert await panel.is_visible() and not await page.locator("#live-map").is_visible()
        assert await panel.locator("code").first.text_content() == "#" + row["id"]
        assert await panel.locator(".node strong").all_text_contents() == [
            "AI Agent", "MINSH", "archive.host"
        ]
        assert "Host replied" in await panel.locator(".endpoint-result.error").inner_text()
        assert "Host reported an error · 20 ms" in await panel.inner_text()
        assert "not recorded" in await panel.inner_text()
        back = panel.get_by_role("button", name="Back to events")
        await back.click()
        await show.wait_for()
        assert await page.locator("#event-result").input_value() == "error"
        assert "51" in await page.locator("#range").inner_text()

        await page.set_viewport_size({"width": 360, "height": 760})
        for sent, reason, caption in [(False, "offline", "Not contacted"), (True, "timeout", "No reply recorded")]:
            row.update(sent=sent, returned=False, reason=reason)
            await page.locator("#sync").click()
            await page.locator(".record:not([open]) summary").click()
            await show.click()
            assert caption in await panel.inner_text()
            assert bool(await panel.locator(".request-link.unsent").count()) == (not sent)
            assert not await panel.locator(".request-link.reply").count()
            assert bool(await panel.locator(".request-link.unconfirmed").count()) == sent
            assert await page.evaluate("document.documentElement.scrollWidth <= innerWidth")
            await back.click()
            await show.wait_for()
        assert not reads
        details = True
        data["keys"][1]["agent_name"] = "Invoice reviewer"
        row.update(capture="errors", time=data["today"] + "T13:31:25.123+00:00")
        row.update(returned=True, reason="host_error", service="mail.mcp", tool="search", approval="accepted")
        await page.locator("#sync").click()
        await page.locator(".record:not([open]) summary").click()
        await show.click()
        assert "mail.mcp / search" in await panel.inner_text()
        assert "Ask accepted" in await panel.inner_text()
        await panel.locator(".payload > div > pre").last.wait_for()
        assert "Unknown mailbox" in await panel.locator(".payload").inner_text()
        assert reads == [{"id":row["key"], "host":"archive", "request":row["id"]}]
        assert await panel.locator(".node strong").first.inner_text() == "Invoice reviewer"
        assert "API key · Invoice review" in await panel.inner_text()
        assert not await panel.locator("private").count()
        assert await page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        assert await panel.locator(".timeline").evaluate("el => el.scrollTop > 0")
        await page.emulate_media(color_scheme="dark")
        await page.set_viewport_size({"width":1366,"height":995})
        await panel.get_by_text("Response JSON").click()
        assert '"isError":true' in await panel.locator(".payload details").inner_text()
        await panel.locator(".history-entry").last.click()
        assert await panel.locator(".diagram code").first.inner_text() == "#26"
        assert not await panel.locator(".payload pre").count()
        await panel.get_by_text("Load earlier calls").click()
        assert await panel.locator(".history-entry").count() == 27
        assert not stream
        await panel.get_by_role("button", name="Live map").click()
        await page.locator("#live-map").wait_for()
        assert await page.locator("#map-key").input_value() == row["key"]
        assert await page.locator("#route-hosts [aria-pressed=true]").get_attribute("data-host") == row["host"]
        assert not await panel.inner_text()
        assert not stream and not await page.locator("#tracing").is_checked()
        await page.locator("#logging select:enabled").wait_for()
        page.once("dialog", lambda dialog: dialog.accept())
        await page.locator("#logging select").select_option("debug")
        await page.get_by_text("Recording all calls", exact=False).wait_for()
        assert changes == [{"id":"Invoice review", "host":"archive", "mode":"debug"}]
        assert not stream
        await page.locator("#tracing").check()
        await page.locator("#terminal .inspect").wait_for()
        assert len(stream) == 1
        await page.locator("#tracing").uncheck()
        assert await page.locator("#stream-state").inner_text() == "Tracing off"
        await page.locator("#terminal .inspect").click()
        await panel.locator(".payload pre").first.wait_for()
        assert len(stream) == 1
        await panel.get_by_label("Tracing", exact=True).click()
        await page.locator("#terminal .inspect").wait_for()
        assert len(stream) == 2
        await browser.close()


@pytest.mark.asyncio
async def test_overview_metric_trends(tmp_path):
    pw = pytest.importorskip("playwright.async_api")
    path = str(tmp_path / "db")
    async with console(path) as (client, _), pw.async_playwright() as playwright:
        await setup(client, path)
        data = await state(client)
        data["today"] = "2026-12-22"
        data["daily"] = {"2026-12-16": {"success": 99}}
        data["monitor"] = {"started": "2026-12-19T12:00:00Z", "gaps": False, "daily": {
            "2026-12-22": {"success": 80, "error": 5, "protocol_success": 7},
            "2026-12-20": {"success": 32, "denied": 3, "protocol_error": 1},
        }}
        data["hosts"] = [{"id": name, "name": name, "status": "ACTIVE", "usage": {}, "online": online}
                         for name, online in [("one.host", True), ("two.host", False)]]

        async def route(r):
            url = httpx.URL(r.request.url)
            if url.path == "/admin/state":
                await r.fulfill(json=data)
            elif url.path == "/admin/events":
                await r.fulfill(json={"events": []})
            else:
                asset = await client.get(url.path)
                await r.fulfill(body=asset.content, content_type=asset.headers["content-type"])

        browser = await playwright.chromium.launch(executable_path=os.getenv("MINSH_TEST_CHROMIUM"))
        page = await browser.new_page(viewport={"width": 1511, "height": 835})
        page.set_default_timeout(5000)
        await page.route("**/*", route)
        await page.goto(ORIGIN + "/admin?section=overview")
        cards = page.locator("#metrics")
        await cards.locator(".calls strong").wait_for()
        assert await cards.locator("strong").all_text_contents() == ["120", "5", "3", "8", "0", "1 / 2"]
        assert await cards.locator(".spark").count() == 3
        assert not await cards.locator(".auth .metric-stats").count()
        assert await cards.locator(".call-trend .error-point").all_text_contents() == ["5"]
        assert await cards.locator(".protocol .metric-stats span").all_text_contents() == ["Avg 2", "Peak 7"]
        assert await cards.locator(".hosts .metric-stats span").all_text_contents() == ["50%", "1 offline"]
        stats = cards.locator(".call-trend .metric-stats span")
        assert await cards.locator(".error small").inner_text() == "4.2% of calls"
        assert await stats.all_text_contents() == ["Peak 85 calls", "Peak 5 failed"]
        await cards.locator(".call-trend .spark").hover()
        assert await stats.all_text_contents() == ["19 Dec UTC", "0 calls · 0 failed"]
        await page.mouse.move(0, 0)
        assert await stats.all_text_contents() == ["Peak 85 calls", "Peak 5 failed"]
        await page.set_viewport_size({"width": 390, "height": 844})
        assert await page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        data["monitor"]["started"] = "2026-12-22T00:00:00Z"
        data["monitor"]["daily"].pop("2026-12-20")
        await page.reload()
        await cards.locator(".calls strong").wait_for()
        assert await cards.locator(".calls strong").inner_text() == "85"
        assert not await cards.locator(".spark").count()
        await cards.get_by_role("button", name="Failed calls").click()
        assert await page.locator("#event-category").input_value() == "call"
        assert await page.locator("#event-result").input_value() == "error"
        await browser.close()


@pytest.mark.asyncio
async def test_console_dashboard_scoped_utc_window(tmp_path):
    path = str(tmp_path / "db")
    devices = DeviceStore(path)
    async with console(path) as (client, owners):
        page = await client.get("/admin")
        for section in ("overview", "map", "hosts", "keys", "security", "guide"):
            assert f'data-section="{section}"' in page.text
        for asset in ("console.js", "app.js", "style.css"):
            response = await client.get("/admin/" + asset)
            assert response.status_code == 200 and response.headers["cache-control"] == "no-store"
        assert await state(client) == {"mode": "locked"}
        await setup(client, path)
        assert (await state(client))["daily"] == {}
        invite, _ = await create_new_enrollment(devices)
        await approve(client, invite.user_code)
        host, _ = await devices.issue_access_token(invite.device_code)
        async with owners.transaction() as db:
            for offset, target, outcome, calls in [
                (0, host.connector_id, "success", 3),
                (-6, host.connector_id, "success", 2),
                (-6, host.connector_id, "denied", 1),
                (-7, host.connector_id, "error", 9),
                (1, host.connector_id, "error", 4),
                (0, "unrelated", "success", 12),
            ]:
                await db.execute("INSERT INTO minsh_counts VALUES(date('now',?),?,?,?)",
                                 (f"{offset} days", target, outcome, calls))
        data = await state(client)
        assert data["endpoint"] == ORIGIN + "/mcp"
        assert data["hosts"][0]["online"] is False
        assert data["hosts"][0]["usage"] == {"success": 5, "denied": 1}
        assert len(data["daily"]) == 2
        assert data["daily"][data["today"]] == {"success": 3}
        await post(client, "logout")
        assert await state(client) == {"mode": "login"}


@pytest.mark.asyncio
async def test_first_owner_atomic_single_use_and_restart(tmp_path):
    path = str(tmp_path / "db")
    async with console(path) as (client, store):
        assert await state(client) == {"mode": "locked"}
        url, phrase = await store.bootstrap()
        link = url.split("#")[1]
        assert link not in (await client.get("/admin")).text
        with pytest.raises(OwnerError):
            await store.bootstrap()
        new = (await store.issue_link("setup", phrase)).split("#")[1]
        assert (
            await post(client, "begin", purpose="setup", link=link, label="Old")
        ).status_code == 403
        flows = [await start(client, "setup", link=new, label="Main") for _ in range(2)]
        keys = [Authenticator(), Authenticator()]
        results = await asyncio.gather(
            *(finish(client, key, flow, new) for key, flow in zip(keys, flows))
        )
        assert sorted(r.status_code for r in results) == [200, 403]
        assert len((await state(client))["passkeys"]) == 1
        assert (
            await post(client, "begin", purpose="setup", label="Replay", link=new)
        ).status_code == 403
        winner = keys[[r.status_code for r in results].index(200)]
    async with console(path) as (client, store):
        with pytest.raises(OwnerError):
            await store.issue_link("setup", phrase)
        assert await state(client) == {"mode": "login"}
        assert (await finish(client, winner, await start(client))).status_code == 200


@pytest.mark.asyncio
async def test_origin_user_verification_and_session_revocation(tmp_path):
    path = str(tmp_path / "db")
    async with console(path) as (client, store):
        key = await setup(client, path)
        old = client.cookies[store.cookie]
        assert (await client.post("/admin/logout", json={})).status_code == 403
        assert (
            await client.post(
                "/admin/logout",
                json={},
                headers={**HEADERS, "Origin": "https://other.example"},
            )
        ).status_code == 403
        assert (await post(client, "logout")).status_code == 200
        client.cookies.set(store.cookie, old)
        assert (await post(client, "create-key", label="Stale")).status_code == 401
        client.cookies.clear()
        for kwargs in ({"flags": 1}, {"origin": "https://other.example"}):
            assert (
                await finish(client, key, await start(client), **kwargs)
            ).status_code == 403
        flow = await start(client)
        result = await finish(client, key, flow)
        assert result.status_code == 200
        assert "HttpOnly" in result.headers["set-cookie"]
        assert "SameSite=strict" in result.headers["set-cookie"]
        assert (await finish(client, key, flow)).status_code == 403
        with sqlite3.connect(path) as db:
            assert client.cookies[store.cookie] not in str(
                db.execute("SELECT * FROM admin_sessions").fetchall()
            )
            db.execute("UPDATE admin_sessions SET expires=0")
        assert (await post(client, "create-key", label="Expired")).status_code == 401


@pytest.mark.asyncio
async def test_backup_requires_existing_key_and_last_key_is_protected(tmp_path):
    path = str(tmp_path / "db")
    async with console(path) as (client, _):
        key = await setup(client, path)
        old = (await state(client))["passkeys"][0]["id"]
        assert (
            await post(client, "begin", purpose="register-backup")
        ).status_code == 400
        assert (
            await finish(client, key, await start(client, "remove", id=old))
        ).status_code == 409
        confirmation = await start(client, "add", label="Backup")
        assert confirmation["kind"] == "get"
        step = await finish(client, key, confirmation)
        assert step.status_code == 200 and step.json()["kind"] == "create"
        assert len((await state(client))["passkeys"]) == 1
        backup = Authenticator()
        assert (await finish(client, backup, step.json())).status_code == 200
        assert len((await state(client))["passkeys"]) == 2
        assert (await finish(client, backup, step.json())).status_code == 403
        assert (
            await finish(client, backup, await start(client, "remove", id=old))
        ).status_code == 200
        await post(client, "logout")
        assert (await finish(client, key, await start(client))).status_code == 403
        assert (await finish(client, backup, await start(client))).status_code == 200


@pytest.mark.asyncio
async def test_mcp_keys_are_independent_and_no_longer_offer_oauth(tmp_path):
    path = str(tmp_path / "db")
    async with console(path) as (client, _):
        for url in (
            "/.well-known/oauth-protected-resource",
            "/.well-known/oauth-authorization-server",
            "/auth/google/login",
            "/auth/google/callback",
            "/oauth/authorize",
        ):
            assert (await client.get(url)).status_code == 404
        for url in ("/oauth/register", "/oauth/token"):
            assert (await client.post(url)).status_code == 404
        await setup(client, path)
        for url in ("/", "/mcp"):
            response = await client.post(
                url, headers={"Authorization": "Bearer retired"}
            )
            assert (
                response.status_code == 401
                and response.headers["WWW-Authenticate"] == "Bearer"
            )
        a, b = [
            (await post(client, "create-key", label=name)).json()["key"]
            for name in ("Chat A", "Chat B")
        ]
        assert a not in (await client.get("/admin/state")).text
        assert (await post(client, "revoke-key", id=a.split("_")[1])).status_code == 200
        assert (
            await client.get("/", headers={"Authorization": "Bearer " + a})
        ).status_code == 401
        assert await ApiKeyStore(path).authenticate(b)
        await post(client, "logout")
        client.headers["Authorization"] = "Bearer " + b
        assert (await post(client, "create-key", label="Denied")).status_code == 401


@pytest.mark.asyncio
async def test_host_revocation_removes_only_its_grants_and_cleans_old_snapshots(
    tmp_path,
):
    path = str(tmp_path / "db")
    async with console(path) as (client, _):
        auth = await setup(client, path)
        store = DeviceStore(path)
        hosts = []
        for name in ("First", "Second"):
            invite, _ = await create_new_enrollment(
                store, device=DeviceMetadata(name=name)
            )
            await approve(client, invite.user_code)
            host, _ = await store.issue_access_token(invite.device_code)
            hosts.append(host.connector_id)
        for label in ("One", "Two"):
            assert (
                await post(client, "create-key", label=label, hosts=hosts)
            ).status_code == 200
        assert all(set(k["hosts"]) == set(hosts) for k in (await state(client))["keys"])
        assert (await post(client, "revoke-host", id=hosts[0])).status_code == 200
        keys = (await state(client))["keys"]
        assert len(keys) == 2 and all(k["hosts"] == hosts[1:] for k in keys)
    # Simulate the row left by a previous version while the host was revoked.
    with sqlite3.connect(path) as db:
        db.execute(
            "INSERT INTO minsh_host_grants(key_id,connector_id,grant_id) VALUES(?,?,?)",
            (keys[0]["id"], hosts[0], "legacy"),
        )
    db.close()
    async with console(path) as (client, _):
        assert (await finish(client, auth, await start(client))).status_code == 200
        fresh = (await state(client))["keys"]
        assert len(fresh) == 2 and all(k["hosts"] == hosts[1:] for k in fresh)


@pytest.mark.asyncio
async def test_delete_only_revoked_host_and_require_fresh_enrollment(tmp_path):
    path = str(tmp_path / "db")
    devices, keys = DeviceStore(path), ApiKeyStore(path)
    async with console(path) as (client, owners):
        auth = await setup(client, path)
        invite, _ = await create_new_enrollment(devices)
        await approve(client, invite.user_code)
        host, token = await devices.issue_access_token(invite.device_code)
        target = host.connector_id
        other, _ = await create_new_enrollment(devices)
        await approve(client, other.user_code)
        kept, _ = await devices.issue_access_token(other.device_code)
        created = await post(
            client, "create-key", label="Chat", hosts=[target, kept.connector_id]
        )
        assert created.status_code == 200
        alias = await keys.assign_alias(target, "dev")
        await keys.count(target, "success")
        assert (await post(client, "delete-host", id=target)).status_code == 404
        assert await devices.authenticate_tunnel(host.tunnel_id, token)
        assert (await post(client, "revoke-host", id=target)).status_code == 200
        async with owners.transaction() as db:
            assert not await owners.delete_revoked_host(db, "another-owner", target)
        pending = await devices.create_enrollment(
            mode=EnrollmentMode.REAUTH, target_connector_id=target, key_id=invite.key_id
        )
        await post(client, "logout")
        assert (await post(client, "delete-host", id=target)).status_code == 401
        assert (await finish(client, auth, await start(client))).status_code == 200
        assert (await post(client, "delete-host", id=target)).status_code == 200
        assert (await post(client, "delete-host", id=target)).status_code == 404
        assert not await devices.lookup_device_code(pending.device_code)
        assert not await devices.authenticate_tunnel(host.tunnel_id, token)
        async with owners.transaction(write=False) as db:
            cursor = await db.execute(
                """SELECT 1 FROM minsh_counts WHERE connector_id=?
                   UNION ALL SELECT 1 FROM connectors WHERE connector_id=?""",
                (target, target),
            )
            assert await cursor.fetchone() is None

    async with console(path) as (client, _):
        assert (await finish(client, auth, await start(client))).status_code == 200
        assert [h["id"] for h in (await state(client))["hosts"]] == [kept.connector_id]
        fresh, _ = await create_new_enrollment(devices)
        assert not await devices.issue_access_token(fresh.device_code)
        await approve(client, fresh.user_code)
        replacement, _ = await devices.issue_access_token(fresh.device_code)
        assert replacement.connector_id != target
        assert await keys.assign_alias(replacement.connector_id, "dev") == alias
        assert (await state(client))["keys"][0]["hosts"] == [kept.connector_id]


@pytest.mark.asyncio
@pytest.mark.parametrize("reason", ["lost", "compromised"])
async def test_recovery_survives_restart_and_revokes_correct_credentials(
    tmp_path, reason
):
    path = str(tmp_path / "db")
    async with console(path) as (client, store):
        key = await setup(client, path)
        raw = (await post(client, "create-key", label="Chat")).json()["key"]
        devices = DeviceStore(path)
        keys = ApiKeyStore(path)
        principal = (await keys.authenticate(raw)).id
        invite, _ = await create_new_enrollment(
            devices, device=DeviceMetadata(name="Laptop")
        )
        preview = await post(client, "preview", code=invite.user_code)
        assert preview.json()["name"] == "Laptop"
        assert (
            await post(client, "approve", id="wrong", code=invite.user_code)
        ).status_code == 400
        await approve(client, invite.user_code)
        assert (await post(client, "preview", code=invite.user_code)).status_code == 400
        host, token = await devices.issue_access_token(invite.device_code)
        pending, _ = await create_new_enrollment(devices)
        await approve(client, pending.user_code)
        with pytest.raises(OwnerError):
            await store.issue_link(reason, "wrong")
        assert (await state(client))["mode"] == "admin"
        assert await keys.authenticate(raw)
        login = await start(client)
        link = (await store.issue_link(reason, key.phrase)).split("#")[1]
        assert (await post(client, "create-key", label="Stale")).status_code == 401
        assert (await finish(client, key, login)).status_code == 403
        assert bool(await keys.authenticate(raw)) == (reason == "lost")
        assert bool(await devices.authenticate_tunnel(host.tunnel_id, token)) == (
            reason == "lost"
        )
        assert bool(await devices.lookup_device_code(pending.device_code)) == (
            reason == "lost"
        )
        with sqlite3.connect(path) as db:
            assert link not in str(db.execute("SELECT * FROM minsh_owner").fetchall())
            db.execute("UPDATE minsh_owner SET deadline=0")
    async with console(path) as (client, store):
        assert (await state(client))["mode"] == "locked"
        assert (
            await post(client, "begin", purpose="setup", label="Expired", link=link)
        ).status_code == 403
        assert (await post(client, "begin", purpose="login")).status_code == 403
        link = (await store.issue_link(reason, key.phrase)).split("#")[1]
        flow = await start(client, "setup", link=link, label="New")
        assert (await finish(client, Authenticator(), flow, link)).status_code == 200
        assert (await state(client))["hosts"][0]["id"] == host.connector_id
        assert (await finish(client, key, await start(client))).status_code == 403
        new = (await post(client, "create-key", label="Test")).json()["key"]
        assert (await keys.authenticate(new)).id == principal


@pytest.mark.asyncio
async def test_legacy_database_requires_clean_installation(tmp_path):
    path = str(tmp_path / "db")
    with sqlite3.connect(path) as db:
        db.execute("CREATE TABLE mux_metadata(key TEXT)")
    with pytest.raises(OwnerError, match="Legacy"):
        async with console(path):
            pytest.fail("Legacy database accepted")
    with sqlite3.connect(path) as db:
        assert not db.execute(
            "SELECT 1 FROM sqlite_master WHERE name='minsh_owner'"
        ).fetchone()


@pytest.mark.parametrize("recovery", [False, True])
def test_revocation_closes_live_socket(tmp_path, recovery):
    path = str(tmp_path / "db")
    app = create_app(Settings(database_path=path))
    owners = OwnerStore(path, ORIGIN)
    devices = DeviceStore(path)
    with TestClient(app, base_url=ORIGIN, headers=HEADERS) as client:
        url, phrase = asyncio.run(owners.bootstrap())
        link = url.split("#")[1]
        step = client.post(
            "/admin/begin", json={"link": link, "purpose": "setup", "label": "Owner"}
        ).json()
        credential = Authenticator().sign(step["options"])
        assert (
            client.post(
                "/admin/finish",
                json={"flow": step["flow"], "credential": credential, "link": link},
            ).status_code
            == 200
        )
        invite, _ = asyncio.run(create_new_enrollment(devices))
        assert (
            client.post(
                "/admin/approve",
                json={"code": invite.user_code, "id": invite.enrollment_id},
            ).status_code
            == 200
        )
        host, token = asyncio.run(devices.issue_access_token(invite.device_code))
        url = f"/v1/tunnels/{host.tunnel_id}"
        headers = {"Authorization": "Bearer " + token}
        with client.websocket_connect(url + "/ws", headers=headers) as ws:
            ws.send_json(
                {
                    "v": 3,
                    "type": "hello",
                    "device": {"name": "Laptop"},
                    "client": {"name": "test", "version": "1"},
                    "platform": {"system": "Linux", "machine": "x86_64"},
                }
            )
            assert ws.receive_json()["type"] == "ready"
            if recovery:
                asyncio.run(owners.issue_link("compromised", phrase))
            else:
                assert (
                    client.post(
                        "/admin/revoke-host", json={"id": host.connector_id}
                    ).status_code
                    == 200
                )
            assert client.get(url, headers=headers).status_code == 401
            assert ws.receive()["code"] == 4003


@pytest.mark.asyncio
async def test_resource_grants_are_transactional_and_rotate_scope(tmp_path):
    path = str(tmp_path / "db")
    devices = DeviceStore(path)
    async with console(path) as (client, owners):
        await setup(client, path)
        invite, _ = await create_new_enrollment(devices)
        await approve(client, invite.user_code)
        host, _ = await devices.issue_access_token(invite.device_code)
        target = host.connector_id
        page = await client.get("/admin?section=keys")
        assert 'data-section="keys">API &amp; Permissions</button>' in page.text
        missing = await post(client, "create-key", label="Reader", hosts=[target], rules={})
        assert missing.status_code == 400
        assert (await state(client))["keys"] == []
        response = await post(client, "create-key", label="Reader", hosts=[target], rules={target: {}})
        key = response.json()["key"].split("_")[1]

        async def grant():
            async with owners.transaction(write=False) as db:
                return tuple(await (await db.execute(
                    "SELECT grant_id,rules FROM minsh_host_grants WHERE key_id=?", (key,)
                )).fetchone())

        previous = await grant()
        assert previous[1] == "{}"
        # The editor must distinguish a saved deny-all selection from Full
        # access, where the host is absent from the rules map.
        assert (await state(client))["keys"][0]["rules"] == {target: {}}
        for limits in [{"unknown": {}}, {target: None}, {target: {"a/../b": "l"}},
                       {target: {"docs": "w"}}, {target: {"docs": "x"}},
                       {target: {"docs": "ask"}}, {target: {"svc.mcp/bin": "ask"}},
                       {target: {"svc.mcp/bin/tool": "auto"}}]:
            rejected = await post(client, "grant-hosts", id=key, hosts=[target], rules=limits)
            assert rejected.status_code == 400
            assert await grant() == previous
        rules = {target: {"docs/sub": "lr", "service.mcp/bin/tool": "x", "service.mcp/bin/send": "ask"}}
        assert (await post(client, "grant-hosts", id=key, hosts=[target], rules=rules)).status_code == 200
        current = await grant()
        assert previous[0] != current[0]
        snapshot = await state(client)
        assert snapshot["keys"][0]["rules"] == rules
        assert [e["action"] for e in snapshot["history"]] == ["change-rules", "grant-rules", "create-key"]
        assert response.json()["key"] not in str(snapshot)
        assert snapshot["hosts"][0]["inventory"] is None
        assert "tunnel_id" not in snapshot["hosts"][0]
        for extra in [{}, {"rules": rules}]:
            await post(client, "grant-hosts", id=key, hosts=[target], **extra)
            assert await grant() == current

        for invalid in [
            {"full_access": [target]},
            {"trusted_hosts": ["other"]},
            {"trusted_hosts": True},
            {"trusted_mcp": {"other": {}}},
            {"trusted_mcp": {target: {"service.mcp": "a" * 64}}},
            {"trusted_mcp": {target: True}},
            {"full_access": [target], "rules": rules},
            {"full_access": ["other"], "rules": {}},
            {"full_access": [target, target], "rules": {}},
            {"full_access": [None], "rules": {}},
            {"full_access": target, "rules": {}},
        ]:
            response = await post(client, "grant-hosts", id=key, hosts=[target], **invalid)
            assert response.status_code == 400
            assert await grant() == current

        full = {"hosts": [target], "rules": {}, "full_access": [target]}
        assert (await post(client, "grant-hosts", id=key, **full)).status_code == 200
        elevated = await grant()
        assert elevated[0] != current[0] and elevated[1] is None
        snapshot = await state(client)
        assert snapshot["keys"][0]["rules"] == {}
        assert snapshot["keys"][0]["hosts"] == [target]
        assert snapshot["history"][0]["action"] == "grant-full-access"
        await post(client, "grant-hosts", id=key, **full)
        assert await grant() == elevated
        await post(client, "grant-hosts", id=key, hosts=[target], rules=rules, full_access=[])
        restored = await grant()
        assert restored[0] not in {current[0], elevated[0]} and restored[1] == current[1]
        assert (await post(client, "create-key", label="Full", **full)).status_code == 200
        created = next(k for k in (await state(client))["keys"] if k["label"] == "Full")
        assert created["rules"] == {} and created["hosts"] == [target]
        assert not created["trusted_hosts"]
        response = await post(client, "grant-hosts", id=key, hosts=[target], trusted_hosts=[target])
        assert response.status_code == 200
        trusted = await grant()
        assert trusted[0] != restored[0] and trusted[1] == restored[1]
        snapshot = await state(client)
        assert next(k for k in snapshot["keys"] if k["id"] == key)["trusted_hosts"] == [target]
        await post(client, "grant-hosts", id=key, hosts=[target], trusted_hosts=[])
        assert (await grant())[0] != trusted[0]


@pytest.mark.asyncio
async def test_existing_key_agent_name_migration_and_edit(tmp_path):
    path = str(tmp_path / "db")
    keys = ApiKeyStore(path)
    async with console(path) as (client, store):
        await setup(client, path)
        devices = DeviceStore(path)
        invite, _ = await create_new_enrollment(devices)
        await approve(client, invite.user_code)
        host, _ = await devices.issue_access_token(invite.device_code)
        raw = (await post(client, "create-key", label="Finance", hosts=[host.connector_id])).json()["key"]
        original = (await state(client))["keys"][0]
        principal = await keys.authenticate(raw)
        routes = await keys.routes(principal)
        cookies = client.cookies
        async with store.transaction() as db:
            await db.execute("ALTER TABLE minsh_auth_keys DROP COLUMN agent_name")
    async with console(path) as (client, _):
        key = original["id"]
        assert (await post(client, "rename-agent", id=key, agent_name="X")).status_code == 401
        client.cookies.update(cookies)
        assert (await state(client))["keys"][0]["agent_name"] == ""
        for bad in (None, "x" * 81, "bad\nname"):
            assert (await post(client, "rename-agent", id=key, agent_name=bad)).status_code == 400
            assert (await post(client, "create-key", label="X", agent_name=bad)).status_code == 400
        assert (await post(client, "rename-agent", id=key)).status_code == 400
        assert (await post(client, "rename-agent", id="unknown", agent_name="X")).status_code == 404
        for value in ("  Финансы  ", "Invoice reviewer", ""):
            response = await post(client, "rename-agent", id=key, agent_name=value)
            assert response.json() == {"agent_name": value.strip()}
            assert (await keys.list_for_principal(principal.id))[0].agent_name == value.strip()
            current = (await state(client))["keys"][0]
            assert current["agent_name"] == value.strip() and current["label"] == original["label"]
            assert await keys.authenticate(raw) == principal
            assert await keys.routes(principal) == routes
        await post(client, "revoke-key", id=key)
        assert (await post(client, "rename-agent", id=key, agent_name="X")).status_code == 404


@pytest.mark.asyncio
async def test_agent_name_creation_and_maps(tmp_path):
    pw = pytest.importorskip("playwright.async_api")
    path = str(tmp_path / "db")
    async with console(path) as (client, _), pw.async_playwright() as playwright:
        await setup(client, path)
        devices = DeviceStore(path)
        invite, _ = await create_new_enrollment(devices)
        await approve(client, invite.user_code)
        host, _ = await devices.issue_access_token(invite.device_code)
        await ApiKeyStore(path).assign_alias(host.connector_id, "archive")

        async def route(r):
            url = httpx.URL(r.request.url)
            if r.request.method == "POST":
                response = await post(client, url.path.split("/")[-1], **r.request.post_data_json)
            else:
                response = await client.get(str(url))
            await r.fulfill(status=response.status_code, body=response.content,
                            content_type=response.headers["content-type"])

        browser = await playwright.chromium.launch(executable_path=os.getenv("MINSH_TEST_CHROMIUM"))
        page = await browser.new_page(viewport={"width": 390, "height": 850})
        page.set_default_timeout(5000)
        await page.route("**/*", route)
        await page.goto(ORIGIN + "/admin?section=keys")
        form = page.locator("#create")
        await form.get_by_label("Key name").fill("Finance")
        await form.get_by_label("Agent name").fill("Invoice reviewer")
        await form.locator("input[name=hosts]").check()
        await page.locator("#create-key").click()
        await page.locator("#done").click()
        keys = page.locator("#key-list")
        await keys.get_by_text("Invoice reviewer").click()
        assert await keys.get_by_label("Agent name").input_value() == "Invoice reviewer"
        await keys.locator("input[name=hosts]").uncheck()
        await keys.get_by_label("Agent name").fill("Второй агент")
        await keys.get_by_text("Save name").click()
        await keys.get_by_text("Второй агент").wait_for()
        assert not await keys.locator("input[name=hosts]").is_checked()
        assert (await state(client))["keys"][0]["hosts"] == [host.connector_id]
        assert await page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        await page.set_viewport_size({"width":1366,"height":870})
        await page.locator("[data-section=map]").click()
        await page.locator("#route-key").get_by_text("Второй агент").wait_for()
        assert "API key · Finance" in await page.locator("#route-key").inner_text()
        await page.locator("[data-section=keys]").click()
        await keys.get_by_label("Agent name").fill("")
        await keys.get_by_text("Save name").click()
        await page.get_by_text("Agent name cleared.").wait_for()
        await page.locator("[data-section=map]").click()
        await page.locator("#route-key").get_by_text("AI Agent").wait_for()
        await browser.close()
