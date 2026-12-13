"""Exercise the comparison protocol without a model or a network service."""

import json
import os
import shlex
from pathlib import Path
from types import SimpleNamespace

import httpx
import pytest

from tests import agent_compare as ab


def test_pipe_experiment_keeps_normal_instructions():
    shell = [{"function": {"name": "minsh", "description": "virtual shell"}}]
    arms = ab.pipe_variants(shell)
    assert arms["benefit"][0]["function"]["description"].endswith(ab.PIPE_BENEFIT)
    assert arms["minsh"][0]["function"]["description"] == "virtual shell"
    assert ab.PIPE_PROMPTS["benefit"] == ab.PIPE_PROMPTS["example"] == ""
    assert ab.PIPE_COMMAND.endswith(ab.MODULE_PIPE)


def test_native_adapter_only_translates_declared_functions():
    arg = {"project": "demo", "symbol": "a'b | cat /other.host"}
    command = ab.translate("lookup_symbol", arg, {"lookup_symbol"})
    target, payload = shlex.split(command)
    assert target == ab.BIN + "lookup_symbol"
    assert json.loads(payload) == arg
    for name, args in [
        ("hidden_fixture", {}),
        ("minsh", {"command": "ls /"}),
        ("cat", {"path": "/other.host/src"}),
        ("ls", {"path": ab.WORK, "unknown": "ignored"}),
    ]:
        with pytest.raises(ValueError):
            ab.translate(name, args, {"ls", "cat"})


def test_scoring_requires_correct_answer_and_evidence():
    answer = ab.compact(ab.TASKS["sources"][1])
    evidence = "\n".join(ab.FILES.values())
    assert ab.grade(answer, "sources", evidence) == "exact"
    assert ab.grade(f"```json\n{answer}\n```", "sources", evidence) == "fenced"
    assert ab.grade(answer, "sources", "") == "unverified"
    assert ab.grade("{}", "sources", evidence) == "incorrect"
    assert ab.grade("No answer", "sources", evidence) == "format"


@pytest.mark.asyncio
async def test_usage_sums_each_model_request_once():
    requests = []

    def respond(request):
        requests.append(json.loads(request.content))
        message = {"role": "assistant", "content": ab.compact(ab.TASKS["array"][1])}
        if len(requests) == 1:
            message = {
                "role": "assistant",
                "content": None,
                "tool_calls": [
                    {
                        "id": "test",
                        "type": "function",
                        "function": {
                            "name": "minsh",
                            "arguments": ab.compact({"command": "ls /"}),
                        },
                    }
                ],
            }
        return httpx.Response(
            200,
            json={
                "usage": {
                    "prompt_tokens": 25,
                    "completion_tokens": 5,
                    "prompt_tokens_details": {"cached_tokens": 15},
                },
                "choices": [{"message": message, "finish_reason": "stop"}],
            },
        )

    async def call(name, args):
        assert name == "minsh" and args == {"command": "ls /"}
        return SimpleNamespace(
            isError=False,
            structuredContent=None,
            content=[SimpleNamespace(type="text", text="a619b27 release-37")],
        )

    async with httpx.AsyncClient(
        base_url="http://test", transport=httpx.MockTransport(respond)
    ) as http:
        result = await ab.run_agent(
            http,
            "fixture",
            SimpleNamespace(call_tool=call),
            [{"function": {"name": "minsh"}}],
            "array",
            "minsh",
            1,
            2,
        )
    assert (result["input"], result["output"], result["cached"]) == (50, 10, 30)
    assert result["success"]
    assert len(requests) == 2 and len(result["operations"]) == 1
    assert "a619b27" not in ab.compact(result)


@pytest.mark.asyncio
@pytest.mark.skipif(
    not os.environ.get("MINSH_TEST_BINARY"), reason="requires a packaged client"
)
@pytest.mark.parametrize("typed", [False, True])
async def test_paired_commands_match(typed):
    async with ab.fixture(
        Path(os.environ["MINSH_TEST_BINARY"]), 12, typed_modules=typed
    ) as (
        client,
        variants,
    ):
        assert len(variants["direct"]) == 16
        assert len(variants["minsh"]) == 1
        help_result = await ab.invoke(client, ab.BIN + "list_modules --help")
        assert ("| jq '.modules[].name'" in help_result.content[0].text) == typed
        await ab.preflight(client, variants)
