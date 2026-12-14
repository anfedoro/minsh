"""Run the user guide examples against an isolated Codebase Memory process on Linux."""

import asyncio
import json
import os
import shutil
from pathlib import Path

import pytest
from mcp import ClientSession, StdioServerParameters
from mcp.client.stdio import stdio_client

GUIDE = Path(__file__).resolve().parents[1] / "docs" / "guide.md"
SERVICE = "/devhost.host/codebase.mcp"


async def prepare(tmp):
    """Index only the fixture. The MINSH client never receives indexing rights."""
    project = tmp / "demo"
    project.mkdir()
    (project / "demo.go").write_text(
        'package demo\n\nfunc Router() string { return "demo" }\n'
        "func Other() int { return 1 }\n"
    )
    cache = tmp / "cache"
    cache.mkdir()
    provider = Path(os.environ["MINSH_TEST_CODEBASE"]).resolve(strict=True)
    bwrap = shutil.which("bwrap")
    assert bwrap, "Codebase verification requires bubblewrap"
    # The provider sees only its executable, the read-only fixture and temporary state.
    command = [
        bwrap,
        "--unshare-all",
        "--die-with-parent",
        "--new-session",
        "--clearenv",
        "--setenv",
        "HOME",
        "/home/test",
        "--setenv",
        "PATH",
        "/bin",
        "--dev",
        "/dev",
        "--proc",
        "/proc",
        "--tmpfs",
        "/tmp",
        "--ro-bind",
        str(provider),
        "/bin/codebase-memory-mcp",
        "--ro-bind",
        str(project),
        "/workspace/projects/demo",
        "--bind",
        str(cache),
        "/home/test",
        "--chdir",
        "/workspace/projects/demo",
        "--",
        "/bin/codebase-memory-mcp",
    ]
    async with (
        stdio_client(StdioServerParameters(command=bwrap, args=command[1:])) as (r, w),
        ClientSession(r, w) as session,
    ):
        await session.initialize()
        result = await session.call_tool(
            "index_repository",
            {"repo_path": "/workspace/projects/demo", "name": "demo"},
        )
        assert not result.isError, result.content
    guide = GUIDE.read_text()
    template = (
        guide.split("## Client configuration\n", 1)[1]
        .split("```toml\n", 1)[1]
        .split("```", 1)[0]
    )
    config = tmp / "config.toml"
    config.write_text(
        template.replace('"/srv/projects"', json.dumps(str(project)))
        .replace('["/opt/mcp/codebase-memory-mcp"]', json.dumps(command))
        .replace("https://minsh.example.org", "http://localhost:3600")
    )
    config.chmod(0o600)
    return config


async def check_examples(run):
    async def checked(line):
        result = await run(line)
        assert not result.isError, (line, result.content)
        return result.content[0].text

    assert "devhost.host" in await checked("ls /")
    assert "codebase.mcp" in await checked("ls /devhost.host")
    assert "AGENTS.md" in await checked("ls " + SERVICE)
    listing = await checked("ls " + SERVICE + "/bin")
    assert "search_graph" in listing and "get_code_snippet" in listing
    assert "index_repository" not in listing
    assert (await run(SERVICE + "/bin/index_repository --help")).isError

    examples = GUIDE.read_text().split("```text\nhelp\n", 1)[1].split("```", 1)[0]
    lines = [line for line in examples.splitlines() if SERVICE in line]
    outputs = {line: await checked(line) for line in lines}
    search = SERVICE + "/bin/search_graph"
    assert "project" in json.loads(outputs["cat " + search])["inputSchema"]["required"]
    assert "query" in outputs[search + " --help"]
    assert "/bin" in outputs["cat " + SERVICE + "/AGENTS.md"]
    results = [
        v
        for k, v in outputs.items()
        if search in k and "Router" in k and "jq " not in k
    ]
    assert len(results) == 3 and len(set(results)) == 1
    assert "demo.Router" in results[0] and "demo.Other" not in results[0]
    assert [v.strip() for k, v in outputs.items() if "jq " in k] == ["demo.Router"]
    snippet = SERVICE + "/bin/get_code_snippet"
    assert "qualified_name" in outputs[snippet + " --help"]
    assert (
        "func Router()"
        in outputs[snippet + " --project demo --qualified_name demo.Router"]
    )


@pytest.mark.skipif(
    not os.getenv("MINSH_TEST_CODEBASE"),
    reason="requires a local Codebase Memory binary",
)
@pytest.mark.asyncio
async def test_codebase_examples(tmp_path):
    if not os.getenv("MINSH_TEST_BINARY"):
        pytest.fail("MINSH_TEST_BINARY is required for Codebase verification")
    async with asyncio.timeout(60):
        config = await prepare(tmp_path)
        params = StdioServerParameters(
            command=os.environ["MINSH_TEST_BINARY"],
            args=[
                "--config",
                str(config),
                "--state-dir",
                str(tmp_path / "state"),
                "stdio",
            ],
            cwd=tmp_path,
        )
        async with stdio_client(params) as (r, w), ClientSession(r, w) as session:
            await session.initialize()

            async def run(line):
                return await session.call_tool("minsh", {"command": line})

            await check_examples(run)
