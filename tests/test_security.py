"""Correlation, confidentiality and cancellation on the current v3 transport."""

import asyncio
import json
import logging
from hashlib import sha256
from types import SimpleNamespace

import pytest

from minsh_server import router
from minsh_server.config import Settings
from minsh_server.main import JsonFormatter
from tests.router_support import Grants, Socket


@pytest.mark.asyncio
async def test_v3_correlation_and_logging(monkeypatch, caplog):
    caplog.set_level(logging.INFO)
    principal = SimpleNamespace(key_id="client")
    monkeypatch.setattr(router, "current_principal", lambda: principal)
    keys = Grants()
    sockets = [Socket(), Socket()]
    active = {str(i): SimpleNamespace(websocket=s) for i, s in enumerate(sockets)}
    gateway = router.Router(keys, Settings(max_device_in_flight=2), active)
    serving = []
    marker = "PRIVATE_SENTINEL"

    async def routes(principal):
        return {
            f"{i}.host": {
                "connector_id": str(i),
                "tunnel_id": str(i),
                "grant_id": "grant",
                "rules": None,
                "credential_generation": 1,
            }
            for i in range(2)
        }

    keys.routes = routes

    async def start():
        task = asyncio.create_task(
            gateway.invoke(f"/0.host/search.mcp/bin/query --q {marker}")
        )
        frame = await sockets[0].receive()
        return task, frame["id"]

    def reply(index, token, text):
        sockets[index].incoming.put_nowait(
            {
                "type": "result",
                "id": token,
                "result": {"content": [{"type": "text", "text": text}]},
            }
        )

    try:
        for i, s in enumerate(sockets):
            device = SimpleNamespace(
                id=str(i), connector_id=str(i), credential_generation=1
            )
            serving.append(
                asyncio.create_task(
                    gateway.serve(s, device, SimpleNamespace(name=str(i)))
                )
            )
            assert (await s.receive())["type"] == "ready"
        a, token_a = await start()
        b, token_b = await start()
        assert token_a != token_b
        reply(1, token_a, "wrong socket")
        reply(0, "unknown", "wrong request")
        reply(0, token_b, marker)
        reply(0, token_b, "duplicate")
        assert (await asyncio.wait_for(b, 2)).content[0].text == marker
        reply(0, token_a, "first")
        assert (await asyncio.wait_for(a, 2)).content[0].text == "first"
        abandoned, token = await start()
        abandoned.cancel()
        with pytest.raises(asyncio.CancelledError):
            await abandoned
        assert not gateway.channels["0"].pending
        next_call, next_id = await start()
        reply(0, token, "late")
        reply(0, next_id, "current")
        assert (await asyncio.wait_for(next_call, 2)).content[0].text == "current"
        assert marker not in caplog.text
        rows = request_logs(caplog)
        for row, frame_id, category in zip(
            rows,
            [token_b, token_a, token, next_id],
            ["success", "success", "cancelled", "success"],
            strict=True,
        ):
            assert row["request_id"] == sha256(frame_id.encode()).hexdigest()[:32]
            assert row["category"] == category
            assert row["duration_ms"] >= 0
            assert frame_id not in json.dumps(rows)
        assert marker not in json.dumps(rows)
    finally:
        for s in sockets:
            s.incoming.put_nowait(None)
        await asyncio.wait_for(asyncio.gather(*serving), 2)


def request_logs(caplog):
    formatter = JsonFormatter()
    return [
        json.loads(formatter.format(record))
        for record in caplog.records
        if record.name == router.__name__ and record.getMessage() == "minsh_request"
    ]


@pytest.mark.asyncio
async def test_request_diagnostics_do_not_log_inputs_or_exceptions(monkeypatch, caplog):
    caplog.set_level(logging.INFO, logger=router.__name__)
    principal = SimpleNamespace(key_id="PRIVATE_KEY")
    monkeypatch.setattr(router, "current_principal", lambda: principal)
    keys = Grants()
    gateway = router.Router(keys, Settings(), {})
    assert not (await gateway.invoke("ls /")).isError
    assert (await gateway.invoke("cat /dev.host/PRIVATE_FILE")).isError
    assert (await gateway.invoke("cat 'PRIVATE_INPUT")).isError

    async def broken_store(principal):
        raise RuntimeError("PRIVATE_EXCEPTION")

    keys.routes = broken_store
    with pytest.raises(RuntimeError):
        await gateway.invoke("ls /")
    principal.key_id = None
    assert (await gateway.invoke("ls /")).isError
    rows = request_logs(caplog)
    assert [row["category"] for row in rows] == [
        "success", "offline", "invalid_command", "internal_error", "denied"
    ]
    assert len({row["request_id"] for row in rows}) == len(rows)
    assert all(
        set(row) == {"event", "message", "request_id", "category", "duration_ms"}
        for row in rows
    )
    assert "PRIVATE_" not in json.dumps(rows)
