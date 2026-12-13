"""The gateway forwards typed v3 results without interpreting their payloads."""

import asyncio
from types import SimpleNamespace

import pytest
from mcp.types import CallToolResult

from minsh_server import router
from minsh_server.config import Settings
from tests.router_support import Grants, Socket


@pytest.mark.asyncio
@pytest.mark.parametrize(
    "payload",
    [
        {"content": []},
        {"isError": True, "content": [{"type": "text", "text": "operation failed"}]},
        {
            "content": [
                {"type": "text", "text": "page 2"},
                {"type": "image", "mimeType": "image/png", "data": "YWJj"},
            ],
            "structuredContent": {"pages": [2], "next": None},
        },
        {
            "content": [
                {
                    "type": "resource_link",
                    "name": "readme",
                    "uri": "file:///docs/readme.txt",
                }
            ]
        },
    ],
)
async def test_v3_results_round_trip(monkeypatch, payload):
    monkeypatch.setattr(
        router, "current_principal", lambda: SimpleNamespace(key_id="caller")
    )
    s = Socket()
    gateway = router.Router(
        Grants(), Settings(), {"link": SimpleNamespace(websocket=s)}
    )
    device = SimpleNamespace(id="link", connector_id="device", credential_generation=1)
    serving = asyncio.create_task(gateway.serve(s, device, SimpleNamespace(name="dev")))
    try:
        assert (await s.receive())["type"] == "ready"
        pending = asyncio.create_task(gateway.invoke("/dev.host/code.mcp/bin/query"))
        request = await s.receive()
        s.incoming.put_nowait(
            {"id": request["id"], "type": "result", "result": payload}
        )
        result = await asyncio.wait_for(pending, 2)
        assert result == CallToolResult.model_validate(payload)
        assert not gateway.channels["link"].metadata
    finally:
        s.incoming.put_nowait(None)
        await asyncio.wait_for(serving, 2)
