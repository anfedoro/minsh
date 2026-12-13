"""Wire-level tests for long-running Streamable HTTP calls."""

import asyncio
import time
from contextlib import asynccontextmanager

import httpx
import pytest
import uvicorn
from mcp.server.fastmcp import FastMCP
from mcp.server.transport_security import TransportSecuritySettings
from sse_starlette.sse import EventSourceResponse


@asynccontextmanager
async def running_server(app):
    server = uvicorn.Server(
        uvicorn.Config(
            app,
            host="127.0.0.1",
            port=0,
            log_config=None,
            access_log=False,
            log_level="critical",
        )
    )
    task = asyncio.create_task(server.serve())
    try:
        for _ in range(100):
            if server.started:
                break
            await asyncio.sleep(0.01)
        assert server.started
        port = server.servers[0].sockets[0].getsockname()[1]
        yield f"http://127.0.0.1:{port}/mcp"
    finally:
        server.should_exit = True
        await task


def make_probe_server() -> FastMCP:
    server = FastMCP(
        "streaming-probe",
        json_response=False,
        stateless_http=True,
        transport_security=TransportSecuritySettings(
            enable_dns_rebinding_protection=False,
        ),
    )

    @server.tool()
    async def sleepy(delay: float) -> str:
        await asyncio.sleep(delay)
        return "LONG_OK"

    @server.tool()
    async def failing(delay: float) -> str:
        await asyncio.sleep(delay)
        raise RuntimeError("expected downstream failure")

    return server


async def collect_call(client: httpx.AsyncClient, url: str, name: str, delay: float) -> tuple[float, bytes]:
    headers = {
        "Accept": "application/json, text/event-stream",
        "Content-Type": "application/json",
        "MCP-Protocol-Version": "2025-06-18",
    }
    started = time.monotonic()
    chunks: list[bytes] = []
    async with client.stream(
        "POST",
        url,
        headers=headers,
        json={
            "jsonrpc": "2.0",
            "id": name,
            "method": "tools/call",
            "params": {"name": name, "arguments": {"delay": delay}},
        },
    ) as response:
        assert response.status_code == 200
        assert response.headers["content-type"].startswith("text/event-stream")
        async for chunk in response.aiter_bytes():
            chunks.append(chunk)
    return time.monotonic() - started, b"".join(chunks)


@pytest.mark.asyncio
async def test_long_silent_call_emits_wire_keepalive_and_final_result() -> None:
    previous_interval = EventSourceResponse.DEFAULT_PING_INTERVAL
    EventSourceResponse.DEFAULT_PING_INTERVAL = 0.05
    try:
        async with running_server(make_probe_server().streamable_http_app()) as url:
            async with httpx.AsyncClient(timeout=None) as client:
                elapsed, body = await collect_call(client, url, "sleepy", 0.16)
    finally:
        EventSourceResponse.DEFAULT_PING_INTERVAL = previous_interval

    assert elapsed >= 0.14
    assert body.count(b": ping") >= 1
    assert b'"text":"LONG_OK"' in body
    assert body.rfind(b"event: message") > body.rfind(b": ping")


@pytest.mark.asyncio
async def test_error_finishes_as_one_final_event_after_keepalive() -> None:
    previous_interval = EventSourceResponse.DEFAULT_PING_INTERVAL
    EventSourceResponse.DEFAULT_PING_INTERVAL = 0.05
    try:
        async with running_server(make_probe_server().streamable_http_app()) as url:
            async with httpx.AsyncClient(timeout=None) as client:
                elapsed, body = await collect_call(client, url, "failing", 0.16)
    finally:
        EventSourceResponse.DEFAULT_PING_INTERVAL = previous_interval

    assert elapsed >= 0.14
    assert body.count(b": ping") >= 1
    assert body.count(b"event: message") == 1
    assert b'"isError":true' in body


@pytest.mark.asyncio
async def test_concurrent_calls_have_independent_streams() -> None:
    previous_interval = EventSourceResponse.DEFAULT_PING_INTERVAL
    EventSourceResponse.DEFAULT_PING_INTERVAL = 0.05
    try:
        async with running_server(make_probe_server().streamable_http_app()) as url:
            async with httpx.AsyncClient(timeout=None) as client:
                short, long = await asyncio.gather(
                    collect_call(client, url, "sleepy", 0.08),
                    collect_call(client, url, "sleepy", 0.22),
                )
    finally:
        EventSourceResponse.DEFAULT_PING_INTERVAL = previous_interval

    short_elapsed, short_body = short
    long_elapsed, long_body = long
    assert short_elapsed < long_elapsed
    assert b'"text":"LONG_OK"' in short_body
    assert b'"text":"LONG_OK"' in long_body
    assert long_body.count(b": ping") >= 1


@pytest.mark.asyncio
async def test_upstream_disconnect_cancels_pending_call() -> None:
    cancelled = asyncio.Event()
    server = FastMCP(
        "disconnect-probe",
        json_response=False,
        stateless_http=True,
        transport_security=TransportSecuritySettings(
            enable_dns_rebinding_protection=False,
        ),
    )

    @server.tool()
    async def cancellable() -> str:
        try:
            await asyncio.sleep(10)
        finally:
            cancelled.set()
        return "UNREACHABLE"

    previous_interval = EventSourceResponse.DEFAULT_PING_INTERVAL
    EventSourceResponse.DEFAULT_PING_INTERVAL = 0.05
    try:
        async with running_server(server.streamable_http_app()) as url:
            async with httpx.AsyncClient(timeout=None) as client:
                headers = {
                    "Accept": "application/json, text/event-stream",
                    "Content-Type": "application/json",
                    "MCP-Protocol-Version": "2025-06-18",
                }
                async with client.stream(
                    "POST",
                    url,
                    headers=headers,
                    json={
                        "jsonrpc": "2.0",
                        "id": "disconnect",
                        "method": "tools/call",
                        "params": {"name": "cancellable", "arguments": {}},
                    },
                ) as response:
                    assert response.status_code == 200
                    first_chunk = await response.aiter_bytes().__anext__()
                    assert b": ping" in first_chunk
            await asyncio.wait_for(cancelled.wait(), timeout=1)
    finally:
        EventSourceResponse.DEFAULT_PING_INTERVAL = previous_interval
