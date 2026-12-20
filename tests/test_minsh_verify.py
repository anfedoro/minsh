"""Offline regression for the standalone verification agent."""

import json
import runpy
import shlex
import sys
from pathlib import Path

import httpx

SCRIPT = Path(__file__).parents[1] / "tools/minsh-verify/verify.py"


def test_local_trial_and_report(tmp_path, monkeypatch, capfd):
    provider = tmp_path / "demo.py"
    provider.write_text(
        """from mcp.server.fastmcp import FastMCP
server = FastMCP("demo")

@server.tool()
def minsh(command: str) -> str:
    assert command == "cat /private-input"
    return "private-result"

server.run(transport="stdio")
""",
        encoding="utf-8",
    )
    agent = runpy.run_path(str(SCRIPT))
    log = tmp_path / "sample.jsonl"
    tool_call = {
        "type": "function",
        "id": "test-call",
        "function": {"name": "minsh", "arguments": '{"command":"cat /private-input"}'},
    }

    async def model(self, url, *, json):
        assert json["tools"][0]["function"]["name"] == "minsh"
        messages = json["messages"]
        if len(messages) == 1:
            message = {"role": "assistant", "tool_calls": [tool_call]}
            reason = "tool_calls"
        else:
            assert messages[-1] == {
                "role": "tool",
                "content": "private-result",
                "tool_call_id": "test-call",
            }
            message = {"role": "assistant", "content": "done"}
            reason = "stop"
        return httpx.Response(
            200,
            request=httpx.Request("POST", url),
            json={
                "choices": [{"message": message, "finish_reason": reason}],
                "usage": {
                    "prompt_tokens": 10,
                    "completion_tokens": 3,
                    "prompt_tokens_details": {"cached_tokens": 4},
                },
            },
        )

    monkeypatch.setattr(httpx.AsyncClient, "post", model)
    monkeypatch.setattr(
        sys,
        "argv",
        [
            str(SCRIPT),
            "--stdio",
            shlex.join([sys.executable, str(provider)]),
            "--log",
            str(log),
            "--prompt",
            "private-prompt",
        ],
    )
    assert agent["main"]() == 0
    assert capfd.readouterr().out.strip() == "done"
    data = log.read_text(encoding="utf-8")
    assert "private-" not in data
    summary = json.loads(data.splitlines()[-1])
    assert summary["uncached_input"] == 12 and summary["output"] == 6
    agent["report"]([str(log)])
    assert "1 calls, 0 failures" in capfd.readouterr().out
