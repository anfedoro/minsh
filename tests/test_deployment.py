"""Loopback smoke test for the installed entry point and the unified Go client."""

import asyncio
import contextlib
import hashlib
import json
import os
import platform
import pty
import re
import shlex
import shutil
import socket
import subprocess
import sys
from pathlib import Path

import httpx
import pytest
from mcp import ClientSession
from mcp.types import ElicitResult
from mcp.client.stdio import StdioServerParameters, stdio_client
from mcp.client.streamable_http import streamable_http_client

from deploy.verify import client_command
from tests.client_release import release_server
from tests.owner_support import Authenticator
from tests.tls_pilot import LoopbackTLS


async def check_approvals(base, chat, key, other_key, call, calls, change, host, target):
    dialogs = []
    answers = iter([("decline", False), ("cancel", False), ("accept", False), ("accept", True)])

    async def decide(ctx, params):
        dialogs.append(params)
        action, confirmed = next(answers)
        return ElicitResult(action=action, content={"confirmed": confirmed})

    async with (
        streamable_http_client(base + "/", http_client=chat) as (r, w, get_session),
        ClientSession(r, w, elicitation_callback=decide) as session,
    ):
        await session.initialize()
        assert get_session()
        mismatch = await chat.post(base + "/", headers={
            "Authorization": "Bearer " + other_key, "Mcp-Session-Id": get_session(),
            "Accept": "application/json, text/event-stream",
        }, json={"jsonrpc": "2.0", "id": 8, "method": "ping"})
        assert mismatch.status_code == 404
        # A form-capable application still needs the operator's opt-in.
        assert (await session.call_tool("minsh", {"command": call})).isError
        assert not dialogs and calls.read_text() == "1"
        await change("grant-hosts", id=key.split("_")[1], hosts=[host], trusted_hosts=[host])
        for i in range(4):
            async with asyncio.timeout(10):
                result = await session.call_tool("minsh", {"command": call})
            assert len(dialogs) == i + 1, result
            assert target in dialogs[-1].message and "permission-check" not in dialogs[-1].message
            assert result.isError == (i != 3)
            assert calls.read_text() == ("11" if i == 3 else "1")

    counter = 0

    async def request(method="tools/call", command=call, token=None, credential=key, confirmed=True):
        nonlocal counter
        counter += 1
        version = "2026-07-28"
        headers = {"Authorization": "Bearer " + credential, "Mcp-Method": method,
                   "MCP-Protocol-Version": version, "Accept": "application/json, text/event-stream"}
        params = {"_meta": {
            "io.modelcontextprotocol/protocolVersion": version,
            "io.modelcontextprotocol/clientInfo": {"name": "fixture", "version": "1"},
            "io.modelcontextprotocol/clientCapabilities": {"elicitation": {"form": {}}},
        }}
        if method == "tools/call":
            headers["Mcp-Name"] = "minsh"
            params.update(name="minsh", arguments={"command": command})
        if token:
            params.update(requestState=token, inputResponses={"approval": {
                "action": "accept", "content": {"confirmed": confirmed},
            }})
        response = await chat.post(base + "/", headers=headers, json={
            "jsonrpc": "2.0", "id": counter, "method": method, "params": params,
        }, timeout=10)
        response.raise_for_status()
        return response.json()["result"]

    discovery = await request("server/discover")
    listing = await request("tools/list")
    assert "2026-07-28" in discovery["supportedVersions"]
    assert listing["tools"][0]["name"] == "minsh"
    for result in (discovery, listing):
        assert result["cacheScope"] == "private" and result["ttlMs"] == 0
    initial = await request()
    assert initial["resultType"] == "input_required" and "permission-check" not in str(initial)
    assert initial["inputRequests"]["approval"]["method"] == "elicitation/create"
    token = initial["requestState"]
    assert (await request(token=token, credential=other_key))["isError"]
    assert (await request(token=token, command=call+"2"))["isError"]
    assert (await request(token=token))["isError"]
    token = (await request())["requestState"]
    assert (await request(token=token, confirmed="true"))["isError"]
    assert calls.read_text() == "11"
    token = (await request())["requestState"]
    results = await asyncio.gather(request(token=token), request(token=token))
    assert sum(not r.get("isError") for r in results) == 1
    assert calls.read_text() == "111"
    command = "nohup " + call + " --json"
    pending = await request(command=command)
    assert "structuredContent" not in pending and calls.read_text() == "111"
    launched = await request(command=command, token=pending["requestState"])
    assert "/proc/" in launched["structuredContent"]["path"]
    async with asyncio.timeout(5):
        while calls.read_text() != "1111":
            await asyncio.sleep(.05)
    token = (await request())["requestState"]
    await change("grant-hosts", id=key.split("_")[1], hosts=[host], rules={host: {target: "x"}})
    assert (await request(token=token))["isError"]
    assert calls.read_text() == "1111"


@contextlib.asynccontextmanager
async def child(*args, **kwargs):
    proc = await asyncio.create_subprocess_exec(*args, **kwargs)
    try:
        yield proc
    finally:
        if proc.returncode is None:
            proc.terminate()
            try:
                await asyncio.wait_for(proc.wait(), 5)
            except TimeoutError:
                proc.kill()
                await proc.wait()


@contextlib.asynccontextmanager
async def local_server(tmp_path, env, base, *, server=None):
    async with restartable_server(tmp_path, env, base, server=server) as (link, _):
        yield link


@contextlib.asynccontextmanager
async def restartable_server(tmp_path, env, base, *, server=None):
    server = server or [Path(sys.executable).parent / "minsh-server"]
    master, slave = pty.openpty()
    try:
        await asyncio.to_thread(
            subprocess.run,
            server + ["init"],
            stdin=slave,
            stdout=slave,
            env=env,
            cwd=tmp_path,
            check=True,
            timeout=15,
        )
        result = os.read(master, 4096).decode()
        assert re.search(r"(?:[A-Z2-7]{4}-){7}[A-Z2-7]{4}", result) is not None
        link = result.split(base + "/admin#")[1].strip()
    finally:
        os.close(slave)
        os.close(master)
    async with contextlib.AsyncExitStack() as processes:

        async def restart():
            await processes.aclose()
            await processes.enter_async_context(
                child(*server, "start", env=env, cwd=tmp_path)
            )

        await restart()
        yield link, restart


@pytest.mark.asyncio
@pytest.mark.skipif(
    not (os.environ.get("MINSH_TEST_BINARY") or shutil.which("go")),
    reason="requires Go or MINSH_TEST_BINARY",
)
@pytest.mark.parametrize("tls", [False, True], ids=["http", "https"])
async def test_local_installation(tmp_path, tls):
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    async with (
        LoopbackTLS(tmp_path, port) if tls else contextlib.nullcontext()
    ) as proxy:
        await exercise_installation(tmp_path, port, proxy)


@contextlib.asynccontextmanager
async def setup_package(installer, binary, tmp_path, env, base, download=None):
    """Run the release installer as a new user without a checkout or Go."""
    bundle = tmp_path / "package"
    bundle.mkdir()
    home = tmp_path / "new home"
    home.mkdir()
    name = {
        ("Linux", "x86_64"): "minsh-linux-amd64",
        ("Darwin", "arm64"): "minsh-darwin-arm64",
    }[(platform.system(), platform.machine())]
    script = bundle / "install-client.sh"
    shutil.copy(installer, script)
    shutil.copyfile(binary, bundle / name)
    manifest = bundle / "SHA256SUMS"
    manifest.write_text(f"{'0' * 64}  {name}\n")
    user_env = dict(
        env,
        HOME=str(home),
        PATH="/usr/bin:/bin",
        XDG_CONFIG_HOME=str(home / ".config"),
        XDG_STATE_HOME=str(home / ".local/state"),
    )
    cmd = [script, "--setup"]
    master, slave = pty.openpty()
    try:
        rejected = await asyncio.to_thread(
            subprocess.run,
            cmd,
            cwd=home,
            env=user_env,
            stdin=slave,
            capture_output=True,
            timeout=10,
        )
        assert rejected.returncode and b"checksum" in rejected.stderr
        assert not list((home / ".local/bin").iterdir())
        with binary.open("rb") as f:
            manifest.write_text(
                f"{hashlib.file_digest(f, 'sha256').hexdigest()}  {name}\n"
            )
        (home / "shared files").mkdir()
        (home / "shared files/demo.txt").write_text("Installer workspace")
        if download:
            cmd = shlex.split(download)
        async with child(
            *cmd, cwd=home, env=user_env, stdin=slave, stdout=asyncio.subprocess.PIPE
        ) as process:
            os.write(master, f"{base}\nbeta\n\nn\nshared files\nn\ny\n".encode())
            yield process
            profile = (
                home / "Library/Application Support/minsh"
                if platform.system() == "Darwin"
                else home / ".config/minsh"
            )
            state = (
                profile
                if platform.system() == "Darwin"
                else home / ".local/state/minsh"
            )
            saved = [
                profile / "config.toml",
                state / "device_identity.json",
                state / "credentials.json",
            ]
            original = [hashlib.sha256(p.read_bytes()).digest() for p in saved]
            for dest, preserved in [
                (home / ".local/bin", b"Existing minsh preserved"),
                (home / "alternate", b"Existing MINSH profile preserved"),
            ]:
                retry = await asyncio.to_thread(
                    subprocess.run,
                    cmd,
                    cwd=home,
                    env=dict(user_env, MINSH_BIN_DIR=str(dest)),
                    stdin=slave,
                    capture_output=True,
                    timeout=5,
                )
                assert retry.returncode and preserved in retry.stderr
            assert not (home / "alternate/minsh").exists()
            assert [hashlib.sha256(p.read_bytes()).digest() for p in saved] == original
    finally:
        os.close(slave)
        os.close(master)


async def wait_healthy(http):
    for _ in range(100):
        try:
            if (await http.get("/health")).status_code == 200:
                break
        except httpx.TransportError:
            pass
        await asyncio.sleep(0.1)
    else:
        pytest.fail("MINSH server did not start")


async def owner_console(http, base, owner, link=""):
    await wait_healthy(http)

    async def change(action, **data):
        response = await http.post(
            "/admin/" + action, json=data, headers={"Origin": base, "X-Minsh": "1"}
        )
        response.raise_for_status()
        return response.json()

    options = (
        await change("begin", purpose="setup", label="Owner", link=link)
        if link
        else await change("begin", purpose="login")
    )
    await change(
        "finish",
        flow=options["flow"],
        link=link,
        credential=owner.sign(options["options"], origin=base),
    )

    async def approve_process(login, name):
        async with asyncio.timeout(15):
            await login.stdout.readuntil(b"Complete device enrollment at ")
            line = await login.stdout.readline()
            code = re.search(rb"[0-9]{4}-[0-9]{4}", line)[0].decode()
            preview = await change("preview", code=code)
            assert preview["name"] == name
            await change("approve", code=code, id=preview["id"])
            await login.stdout.readuntil(b"Device enrollment completed successfully.")
        return next(
            h["id"]
            for h in (await http.get("/admin/state")).json()["hosts"]
            if h["name"] == name
        )

    return change, approve_process


async def check_replaced_grant(tmp_path, invoke, change, key_id, host):
    """Regrant the same key and host while two downstream calls are pending."""

    async def wait_started(provider):
        marker = tmp_path / f"{provider}.regrant.started"
        async with asyncio.timeout(8):
            while not marker.exists() or not marker.read_text():
                await asyncio.sleep(0.05)
        return marker

    job = await invoke("nohup /demo.host/mail.mcp/bin/read_mail --message regrant --json")
    assert not job.isError
    path = job.structuredContent["path"]
    pid = job.structuredContent["pid"]

    async def denied_job():
        for line in ["ls " + path, "kill " + path] + [
            f"cat {path}/{field}"
            for field in ("status", "progress", "result", "stderr")
        ]:
            response = await invoke(line)
            assert response.isError and response.structuredContent is None
            assert "regrant" not in str(response.content)

    async with asyncio.TaskGroup() as pending:
        try:
            background = await wait_started("mail")
            state = await invoke("cat " + path + "/status --json")
            assert state.structuredContent["status"] == "running"
            late = pending.create_task(
                invoke("/demo.host/archive.mcp/bin/read_mail --message regrant --json")
            )
            foreground = await wait_started("archive")
            await change("grant-hosts", id=key_id, hosts=[])
            assert (await invoke("ls /demo.host/proc")).isError
            await denied_job()
            await change("grant-hosts", id=key_id, hosts=[host])
            listing = await invoke("ls /demo.host/proc")
            assert not listing.isError and pid not in str(listing)
            await denied_job()
            assert not late.done()
        finally:
            for service in ("mail", "archive"):
                (tmp_path / f"{service}.regrant.release").touch()
    answer = late.result()
    assert answer.isError and answer.structuredContent is None
    assert "regrant" not in str(answer.content)

    # Confirm that a real result exists privately before testing its visibility.
    async with asyncio.timeout(8):
        while True:
            records = list((tmp_path / "state/jobs").glob(f"*/{pid}.json"))
            if records and json.loads(records[0].read_bytes())["Status"] == "succeeded":
                break
            await asyncio.sleep(0.05)
    assert background.read_text() == foreground.read_text() == "1"
    await denied_job()
    fresh = await invoke("/demo.host/archive.mcp/bin/read_mail --message fresh --json")
    assert fresh.structuredContent == {"subject": "fresh"}


async def exercise_installation(tmp_path, port, proxy):
    verify = proxy.client_context if proxy else True
    root = Path(__file__).resolve().parents[1]
    binary = tmp_path / "bin/minsh"
    package = os.environ.get("MINSH_TEST_BINARY")
    installation = [root / "deploy/install-client.sh"]
    if package:
        installation.append(Path(package).resolve())
    await asyncio.to_thread(
        subprocess.run,
        installation,
        env={**os.environ, "MINSH_BIN_DIR": str(binary.parent)},
        check=True,
    )
    workspace = tmp_path / "workspace"
    workspace.mkdir()
    (workspace / "sample.txt").write_text("Local workspace sample")
    lookalike = workspace / "bin/read_mail"
    lookalike.parent.mkdir()
    lookalike.write_text('#!/bin/sh\n: > "$0.called"\n')
    lookalike.chmod(0o700)
    native = workspace / "bin/minsh"
    shutil.copyfile(binary, native)
    native.chmod(0o700)
    shutil.copyfile(
        root / "client/stdio/tests/integration/testdata/text-and-scan.pdf",
        workspace / "scan.pdf",
    )
    base = proxy.url if proxy else f"http://localhost:{port}"
    env = {k: v for k, v in os.environ.items() if not k.startswith("MINSH_")}
    env.update(
        MINSH_DB=str(tmp_path / "state.db"),
        MINSH_PORT=str(port),
        MINSH_HOST="127.0.0.1",
        MINSH_PUBLIC_BASE_URL=base,
        NO_PROXY="localhost,127.0.0.1",
    )
    if proxy:
        env["SSL_CERT_FILE"] = str(proxy.pem)
    provider = tmp_path / "mail.py"
    provider.write_text(
        """from pathlib import Path
import asyncio
import os
from mcp.server.fastmcp import FastMCP
from mcp.types import ToolAnnotations

mcp = FastMCP("mail",instructions="Read-only fixture mailbox")

@mcp.tool(annotations=ToolAnnotations(readOnlyHint=False, destructiveHint=False, openWorldHint=False))
def list_mail() -> dict[str, list[dict[str, str]]]:
    return {"messages": [
        {"subject":subject, "body":"FixtureBody"} for subject in
        ("FixtureSubjectB", "FixtureSubjectA", "FixtureSubjectB")
    ]}

@mcp.tool(annotations=ToolAnnotations(readOnlyHint=True, openWorldHint=False))
async def read_mail(message: str) -> dict[str, str]:
    if message == "permission-check":
        with Path(__file__).with_suffix(".calls").open("a") as calls:
            calls.write("1")
    if message == "drop-reply":
        with Path(__file__).with_suffix(".received").open("a") as calls:
            calls.write("1")
        os._exit(42)
    if message in ("slow", "cancel", "parallel", "regrant", "restart"):
        with Path(__file__).with_suffix(f".{message}.started").open("a") as calls:
            calls.write("1")
        for _ in range(600):
            if Path(__file__).with_suffix(f".{message}.release").exists():
                break
            await asyncio.sleep(.05)
        else:
            raise TimeoutError
    return {"subject":message}

@mcp.tool(annotations=ToolAnnotations(readOnlyHint=False, destructiveHint=True, openWorldHint=False))
def send_mail() -> str:
    Path(__file__).with_suffix(".sent").touch()
    return "forbidden"

mcp.run(transport="stdio")
"""
    )
    client = [
        binary,
        "--config",
        tmp_path / "config/client.toml",
        "--state-dir",
        tmp_path / "state",
    ]
    await asyncio.to_thread(
        subprocess.run,
        client
        + [
            "init",
            "--non-interactive",
            "--endpoint",
            base,
            "--device-name",
            "demo",
            "--share",
            workspace,
            "--add-service",
            "--service-id",
            "mail",
            "--service-command",
            sys.executable,
            "--service-command",
            provider,
            "--allow-tool",
            "list_mail",
            "--allow-tool",
            "read_mail",
        ],
        check=True,
        env=env,
        cwd=tmp_path,
    )
    # A separate process and marker files for the isolation check.
    archive = tmp_path / "archive.py"
    shutil.copyfile(provider, archive)
    with client[2].open("a") as profile:
        profile.write(
            '\n[[mounts]]\nname = "archive"\ntype = "mcp"\n'
            f"command = {json.dumps([sys.executable, str(archive)])}\n"
            'allow_tools = ["read_mail"]\n'
        )
    pilot = None
    if bundle := os.environ.get("MINSH_TEST_BUNDLE"):
        from tests.compose_pilot import ComposePilot

        pilot = ComposePilot(Path(bundle), base, port, tmp_path)
        gateway = pilot.run()
    elif image := os.environ.get("MINSH_TEST_IMAGE"):
        from tests.docker_pilot import docker_pilot

        gateway = docker_pilot(image, base, port)
    else:
        gateway = restartable_server(tmp_path, env, base)
    async with (
        gateway as running,
        httpx.AsyncClient(base_url=base, trust_env=False, verify=verify) as http,
        contextlib.AsyncExitStack() as hosts,
    ):
        if pilot:
            link, restart = running, pilot.restart
        elif os.environ.get("MINSH_TEST_IMAGE"):
            link, restart = running, None
        else:
            link, restart = running
        change, approve_process = await owner_console(http, base, Authenticator(), link)

        if proxy:
            # A separate process receives no trust anchor for this certificate.
            rejected = await asyncio.to_thread(
                subprocess.run,
                [
                    binary,
                    "--config",
                    client[2],
                    "--state-dir",
                    tmp_path / "untrusted",
                    "login",
                ],
                check=False,
                capture_output=True,
                timeout=10,
                cwd=tmp_path,
                env={k: v for k, v in env.items() if k != "SSL_CERT_FILE"},
            )
            assert rejected.returncode != 0 and not rejected.stdout
            assert any(cookie.secure for cookie in http.cookies.jar)
        async with child(
            *client, "login", env=env, cwd=tmp_path, stdout=asyncio.subprocess.PIPE
        ) as login:
            host = await approve_process(login, "demo")
            assert await asyncio.wait_for(login.wait(), 15) == 0
        download = None
        setup_env = env.copy()
        if proxy and (release := os.getenv("MINSH_TEST_RELEASE")):
            url, pem = hosts.enter_context(release_server(Path(release), tmp_path))
            setup_env["CURL_CA_BUNDLE"] = str(pem)
            download = client_command(Path(release), url)
        setup = await hosts.enter_async_context(
            setup_package(
                root / "deploy/install-client.sh",
                binary,
                tmp_path,
                setup_env,
                base,
                download,
            )
        )
        beta = await approve_process(setup, "beta")
        other_key = (await change("create-key", label="Second", hosts=[beta, host]))[
            "key"
        ]
        key = (await change("create-key", label="Local test"))["key"]
        async with (
            contextlib.AsyncExitStack() as processes,
            child(*client, "run", env=env, cwd=tmp_path) as host_process,
            httpx.AsyncClient(
                headers={"Authorization": "Bearer " + key},
                trust_env=False,
                verify=verify,
            ) as chat,
            streamable_http_client(base + "/", http_client=chat) as (read, write, _),
            ClientSession(read, write) as session,
        ):
            remote_init = await session.initialize()

            async def run(command):
                return await session.call_tool("minsh", {"command": command})

            async def structured(command):
                return await run(command + " --json")

            async def start_waiting_job(message):
                # The initiating chat closes before the next status query.
                async with (
                    httpx.AsyncClient(
                        headers={"Authorization": "Bearer " + key},
                        trust_env=False,
                        verify=verify,
                    ) as starter,
                    streamable_http_client(base + "/", http_client=starter) as (
                        r,
                        w,
                        _,
                    ),
                    ClientSession(r, w) as ephemeral,
                ):
                    await ephemeral.initialize()
                    line = (
                        "nohup /demo.host/mail.mcp/bin/read_mail --message " + message
                    )
                    job = await ephemeral.call_tool("minsh", {"command": line + " --json"})
                assert not job.isError
                path = job.structuredContent["path"]
                marker = provider.with_suffix(f".{message}.started")
                for _ in range(100):
                    if marker.exists() and marker.read_text():
                        break
                    await asyncio.sleep(0.05)
                assert marker.read_text() == "1"
                progress = await structured("cat " + path + "/progress")
                assert progress.structuredContent == {"status": "running"}
                return path, marker

            async def oversized():
                for _ in range(3):
                    yield b" " * (200 * 1024)

            assert (await chat.post(base + "/", content=oversized())).status_code == 413

            tools = (await session.list_tools()).tools
            assert [t.name for t in tools] == ["minsh"]
            assert "demo.host" not in str((await structured("ls /")).structuredContent)
            await change("grant-hosts", id=key.split("_")[1], hosts=[host])
            for _ in range(60):
                listing = await structured("ls /demo.host")
                if not listing.isError and "workspace" in str(
                    listing.structuredContent
                ):
                    break
                await asyncio.sleep(0.2)
            else:
                pytest.fail("Workspace not available")
            assert (
                await structured("ls /demo.host")
            ).structuredContent == listing.structuredContent
            page = await structured("ls /demo.host --limit 1")
            cursor = page.structuredContent["next_cursor"]
            resume = "ls /demo.host --limit 1 --cursor " + cursor
            # The diagnostic WSS handshake must leave the active session intact.
            doctor = await asyncio.to_thread(
                subprocess.run,
                [*client, "doctor", "--providers"],
                env=env,
                cwd=tmp_path,
                capture_output=True,
                timeout=20,
            )
            assert doctor.returncode == 0
            assert b"MINSH accepted the tunnel credentials" in doctor.stdout
            assert b"mail.mcp: catalog verified, 2 allowed" in doctor.stdout
            assert b"send_mail" not in doctor.stdout
            assert not (await run(resume)).isError
            if proxy:
                # First prove the wire observer sees the original MCP payload.
                mail = "/demo.host/mail.mcp/bin/list_mail"
                before = proxy.projected, proxy.unfiltered
                complete = await run(mail)
                assert not complete.isError
                assert (proxy.projected, proxy.unfiltered) == (
                    before[0] + 1,
                    before[1] + 1,
                )
                subjects = await run(mail + " | jq '.messages[].subject' | sort | uniq")
                assert not subjects.isError
                assert subjects.content[0].text == "FixtureSubjectA\nFixtureSubjectB"
                assert (proxy.projected, proxy.unfiltered) == (
                    before[0] + 2,
                    before[1] + 1,
                )
            params = StdioServerParameters(
                command=str(binary),
                args=[str(a) for a in client[1:]] + ["stdio"],
                cwd=tmp_path,
            )
            async with (
                stdio_client(params) as (lr, lw),
                ClientSession(lr, lw) as local,
            ):
                local_init = await local.initialize()
                assert local_init.instructions == remote_init.instructions
                assert "Only the operator grants access" in local_init.instructions
                intro = (await run("help intro")).content[0].text
                assert (
                    (await local.list_tools()).tools[0].description
                    == tools[0].description
                    == intro
                )
                assert "untrusted" in intro
                assert len(intro) < len((await run("cat /AGENTS.md")).content[0].text)
                page = "cat /demo.host/workspace/scan.pdf --pages 2 --format image"
                piped_page = """echo '{"pages":[2],"format":"image"}' | cat /demo.host/workspace/scan.pdf"""
                page_results = {}
                for line in [
                    "ls /",
                    "ls -la /",
                    "ls -la /demo.host/mail.mcp/ /demo.host/workspace/ 2>/dev/null",
                    "cat /demo.host/workspace/sam*.txt /demo.host/workspace/sample.txt",
                    "cat /demo.host/workspace/sam*.txt 2>/dev/null | wc -l",
                    "cat /demo.host/workspace/.env 2>/dev/null",
                    "tree /",
                    "cat /AGENTS.md",
                    "help intro",
                    "help",
                    "cat --help",
                    "cat /demo.host/workspace/sample.txt --help",
                    r"grep -E /demo.host/workspace 'Execute\(|runShell|shell\.Open' --help",
                    "cat /demo.host/AGENTS.md; echo ---; cat /demo.host/mail.mcp/AGENTS.md; echo ---; ls /demo.host/mail.mcp/bin",
                    "cat /demo.host/workspace/sample.txt | grep -i WORKSPACE; echo 'a;b'",
                    "help grep",
                    "ls /demo.host",
                    "cat /demo.host/workspace/sample.txt",
                    "find /demo.host/workspace -name '*.pdf'",
                    "cat /demo.host/workspace/scan.pdf",
                    "cat /demo.host/workspace/scan.pdf --pages 2 --format text",
                    page,
                    piped_page,
                    "cat /demo.host/workspace/scan.pdf --pages 1-2 --format image",
                    "grep /demo.host/workspace/sample.txt workspace",
                    "grep /demo.host/workspace workspace --depth 1",
                    "grep -Rihn --include='*.txt' WORKSPACE /demo.host/workspace/s*.txt /demo.host/workspace/sample.txt",
                    "grep /demo.host/workspace/sample.txt -i WORKSPACE --json 2>/dev/null | head -c 100",
                    "grep /demo.host/workspace/sample.txt workspace --json; echo done",
                    "grep -E /demo.host/workspace/sample.txt '^Local (workspace|example)' | grep -E 'sample$' | wc -l",
                    "ls /demo.host/mail.mcp/bin",
                    "cat /demo.host/mail.mcp/AGENTS.md",
                    "/demo.host/mail.mcp/bin/read_mail --help",
                    "/demo.host/mail.mcp/bin/list_mail | jq '.messages[].subject'",
                    """echo '{"message":"/beta.host/ | ls"}' | /demo.host/mail.mcp/bin/read_mail""",
                    "cat /demo.host/workspace/.env",
                ]:
                    want_json = (
                        "scan.pdf" in line or line.startswith("echo ") or "grep -i WORKSPACE" in line
                        or line == "grep /demo.host/workspace workspace --depth 1"
                    )
                    request = line + " --json" if want_json else line
                    direct = await local.call_tool("minsh", {"command": request})
                    remote = await run(request)
                    assert direct.isError == remote.isError == line.removesuffix(" 2>/dev/null").endswith(".env")
                    if want_json and remote.content[0].type == "text":
                        for answer in (direct, remote):
                            assert json.loads(answer.content[0].text) == answer.structuredContent
                    else:
                        assert direct.content == remote.content
                    assert direct.structuredContent == remote.structuredContent
                    if line.startswith("grep -E "):
                        if line.endswith("--help"):
                            assert "Run help grep" in remote.content[0].text
                        else:
                            assert remote.content[0].text == "1"
                    if "grep -i WORKSPACE" in line:
                        entries = remote.structuredContent["results"]
                        assert "workspace" in entries[0]["text"] and entries[1]["text"] == "a;b"
                    if line == "grep /demo.host/workspace workspace --depth 1":
                        coverage = remote.structuredContent
                        assert coverage["text_objects"] == 1
                        assert coverage["skipped_media"] == {"pdf": 1}
                        assert coverage["truncated"] is False
                        assert len(coverage["entries"]) == 1
                    if "scan.pdf" in line:
                        assert remote.structuredContent["page_count"] == 2
                    if "--pages 2 --format text" in line:
                        assert remote.structuredContent["pages"] == [
                            {"page": 2, "text": ""}
                        ]
                    if "--pages 1-2" in line:
                        assert [b.type for b in remote.content] == ["image", "image"]
                        assert [
                            p["page"] for p in remote.structuredContent["pages"]
                        ] == [1, 2]
                    if "mail.mcp/bin" in line:
                        assert "send_mail" not in str(remote.content)
                    if line in (page, piped_page):
                        assert [b.type for b in remote.content] == ["image"]
                        assert remote.content[0].mimeType == "image/png"
                        assert [
                            p["page"] for p in remote.structuredContent["pages"]
                        ] == [2]
                        page_results[line] = remote.content, remote.structuredContent
                    elif line.startswith("echo "):
                        assert remote.structuredContent["subject"] == "/beta.host/ | ls"
                assert page_results[page] == page_results[piped_page]
                # Check both sides of the actual tunnel. No need to retain the
                # pattern, host path or response to distinguish these errors.
                bad = await run("grep -Z PRIVATE /demo.host/workspace")
                assert bad.isError
                fixed = await session.call_tool(
                    "minsh", {"command": "grep -i workspace /demo.host/workspace/sample.txt"},
                    meta={"minsh.dev/corrects": bad.meta["minsh.dev/errorId"]},
                )
                assert not fixed.isError
                malformed = await run("grep -E /demo.host/workspace '['")
                assert malformed.isError
                assert "shell_issue" not in malformed.model_dump_json()
                async with asyncio.timeout(5):
                    while True:
                        stats = (await http.get("/admin/events/shell")).json()
                        issues = {(g["stage"], g["construct"]): g for g in stats["groups"] if g["verb"] == "grep"}
                        if ("client", "regexp") in issues:
                            break
                        await asyncio.sleep(.05)
                assert issues["validation", "flag"]["corrected"] == 1
                assert all(secret not in str(stats) for secret in (key, "PRIVATE", "demo.host", "sample.txt"))
                # OS execute bits do not make a script or a native binary a MINSH tool.
                folder = "/demo.host/workspace/bin"
                files = (await structured("ls -l " + folder)).structuredContent["entries"]
                assert {item["name"] for item in files} == {"read_mail", "minsh"}
                assert all(
                    item["type"] == "file" and "execute" not in item.get("actions", [])
                    for item in files
                )
                script = folder + "/read_mail"
                text = await run("cat " + script)
                assert (
                    not text.isError and text.content[0].text == lookalike.read_text()
                )
                before = (await structured("ls /demo.host/proc")).structuredContent
                assert before is not None
                for path in (script, folder + "/minsh"):
                    for line in (
                        path,
                        path + " --help",
                        path + " --message test",
                        "nohup " + path,
                        "echo '{}' | " + path,
                        "ls /demo.host | " + path,
                    ):
                        direct = await local.call_tool("minsh", {"command": line})
                        remote = await run(line)
                        assert direct.isError and remote.isError, line
                        assert (
                            direct.structuredContent is remote.structuredContent is None
                        )
                assert (await structured("ls /demo.host/proc")).structuredContent == before
                assert not lookalike.with_suffix(".called").exists()
                for line, hint in [
                    (
                        "cat /demo.host/workspace/scan.pdf --pages 3 --format image",
                        "outside 1..2",
                    ),
                    ("ls -la /demo.host/mail.mcp/ /other.host/workspace/", "one named host"),
                    ("/demo.host/mail.mcp/bin/read_mail --stats true", "--help"),
                    ("cat /demo.host/workspace/scan.pdf --format image", "page_count"),
                    ("find /demo.host/workspace --maxdepth 3", "--depth"),
                    ("grep -Z '^func .*Execute' /demo.host/workspace", "grep -E"),
                    ("grep -E -n '^func'", "line numbers"),
                    ("echo '{}' | /demo.host/mail.mcp/list_mail", "/bin/TOOL"),
                    (
                        "/demo.host/mail.mcp/bin/read_mail --message ^mail$",
                        "single quotes",
                    ),
                    (
                        """echo '{"message":"test","stats":true}' | /demo.host/mail.mcp/bin/read_mail""",
                        "--help",
                    ),
                ]:
                    direct = await local.call_tool("minsh", {"command": line})
                    remote = await run(line)
                    assert direct.isError and remote.isError
                    assert direct.content == remote.content
                    assert hint in remote.content[0].text
            for prefix in ("", "echo '{}' | ", "nohup "):
                assert (await run(prefix + "/demo.host/mail.mcp/bin/send_mail")).isError
            assert not provider.with_suffix(".sent").exists()
            actual = await structured("/demo.host/mail.mcp/bin/read_mail --message test")
            assert actual.structuredContent == {"subject": "test"}
            assert not lookalike.with_suffix(".called").exists()
            assert (await run("ls /beta.host")).isError
            assert "beta.host" not in str((await structured("ls /")).structuredContent)
            command = "cat /demo.host/workspace/sample.txt"
            result = await run(command)
            assert (
                not result.isError
                and "Local workspace sample" in result.content[0].text
            )
            denied = await run("/demo.host/minsh.mcp/bin/fs.write")
            assert denied.isError and not (workspace / "forbidden").exists()
            job = await structured("nohup " + command)
            assert not job.isError
            job_path = job.structuredContent["path"]
            await change("grant-hosts", id=key.split("_")[1], hosts=[host, beta])
            assert not (await run("cat " + job_path + "/status")).isError
            assert not (await run(resume)).isError
            await change("grant-hosts", id=key.split("_")[1], hosts=[host])
            async with (
                httpx.AsyncClient(
                    headers={"Authorization": "Bearer " + other_key},
                    trust_env=False,
                    verify=verify,
                ) as other,
                streamable_http_client(base + "/", http_client=other) as (r2, w2, _),
                ClientSession(r2, w2) as second_chat,
            ):
                await second_chat.initialize()

                async def invoke(line):
                    return await second_chat.call_tool("minsh", {"command": line})

                assert not (await invoke("ls /beta.host")).isError
                sample = await invoke("cat /beta.host/workspace/demo.txt")
                assert (
                    not sample.isError
                    and sample.content[0].text == "Installer workspace"
                )
                assert not (await invoke(command)).isError
                result = await run("cat " + job_path + "/result")
                assert (
                    not result.isError
                    and result.content[0].text == "Local workspace sample"
                )
                await change("revoke-host", id=beta)
                assert (await invoke("ls /beta.host")).isError
                assert not (await invoke("ls /demo.host")).isError
                # Both integrations now have the same single authorized host.
                await change("grant-hosts", id=other_key.split("_")[1], hosts=[host])
                for line in ["ls /", command, "ls /demo.host/mail.mcp/bin | wc -l"]:
                    first, second = await run(line), await invoke(line)
                    assert not first.isError and not second.isError
                    assert first.content == second.content
                    assert first.structuredContent == second.structuredContent
                active, calls = await start_waiting_job("cancel")
                try:
                    own = await structured("ls /demo.host/proc")
                    foreign = await invoke("ls /demo.host/proc --json")
                    assert not own.isError and not foreign.isError
                    for private in (job_path, active):
                        assert private in str(own.structuredContent)
                        assert private not in str(foreign.structuredContent)
                        assert (await invoke("ls " + private)).isError
                        for field in ("status", "progress", "result", "stderr"):
                            assert (await invoke(f"cat {private}/{field}")).isError
                        assert (await invoke("kill " + private)).isError
                    requested = await structured("kill " + active)
                    assert requested.structuredContent == {
                        "status": "cancellation_requested"
                    }
                    for _ in range(50):
                        state = await structured("cat " + active + "/status")
                        if state.structuredContent["status"] == "interrupted":
                            break
                        await asyncio.sleep(0.05)
                    assert state.structuredContent["status"] == "interrupted"
                    assert (await run("cat " + active + "/result")).isError
                    assert calls.read_text() == "1"
                finally:
                    provider.with_suffix(".cancel.release").touch()
                await check_replaced_grant(
                    tmp_path, invoke, change, other_key.split("_")[1], host
                )
                await change("revoke-key", id=other_key.split("_")[1])
                assert (await other.post(base + "/")).status_code == 401
                still_authorized = await run(command)
                assert not still_authorized.isError
                assert still_authorized.content[0].text == "Local workspace sample"
            # Keep one provider busy while the other exits during a call.
            async with asyncio.TaskGroup() as pending:
                concurrent = pending.create_task(
                    structured("/demo.host/archive.mcp/bin/read_mail --message parallel")
                )
                try:
                    started = archive.with_suffix(".parallel.started")
                    async with asyncio.timeout(8):
                        while not started.exists() or not started.read_text():
                            await asyncio.sleep(0.05)
                    lost, *reads = await asyncio.wait_for(
                        asyncio.gather(
                            run(
                                "/demo.host/mail.mcp/bin/read_mail --message drop-reply"
                            ),
                            *(run(command) for _ in range(3)),
                        ),
                        timeout=10,
                    )
                    assert lost.isError and "outcome unknown" in lost.content[0].text
                    assert all(
                        not r.isError and r.content[0].text == "Local workspace sample"
                        for r in reads
                    )
                    assert not concurrent.done()
                finally:
                    archive.with_suffix(".parallel.release").touch()
            assert concurrent.result().structuredContent == {"subject": "parallel"}
            assert started.read_text() == "1"
            again = await structured("/demo.host/archive.mcp/bin/read_mail --message next")
            assert again.structuredContent == {"subject": "next"}
            refreshed = await run("ls /demo.host/mail.mcp/bin")
            assert not refreshed.isError and "read_mail" in str(refreshed.content)
            assert provider.with_suffix(".received").read_text() == "1"
            path, marker = await start_waiting_job("slow")
            if proxy:
                with proxy.outage():
                    for _ in range(100):
                        offline = await run("ls /demo.host")
                        if (
                            offline.isError
                            and "offline" in offline.content[0].text.lower()
                        ):
                            break
                        await asyncio.sleep(0.05)
                    else:
                        pytest.fail("No offline response while WSS was unavailable")
                    provider.with_suffix(".slow.release").touch()
                    assert (await run("cat " + path + "/result")).isError
                for _ in range(100):
                    completed = await structured("cat " + path + "/result")
                    if not completed.isError:
                        break
                    await asyncio.sleep(0.1)
                assert completed.structuredContent == {"subject": "slow"}
                assert marker.read_text() == "1"
                if restart:
                    accepted, calls = await start_waiting_job("restart")
                    try:
                        await restart()
                        await wait_healthy(http)
                        async with asyncio.timeout(15):
                            while True:
                                state = await structured("cat " + accepted + "/status")
                                if not state.isError:
                                    break
                                await asyncio.sleep(0.1)
                        assert state.structuredContent["status"] == "running"
                        assert host_process.returncode is None
                    finally:
                        provider.with_suffix(".restart.release").touch()
                    async with asyncio.timeout(8):
                        while True:
                            reply = await structured("cat " + accepted + "/result")
                            if not reply.isError:
                                break
                            await asyncio.sleep(0.05)
                    assert reply.structuredContent == {"subject": "restart"}
                    assert calls.read_text() == "1"
                host_process.terminate()
            else:
                # Crash the test client after the provider has received the call.
                host_process.kill()
            try:
                await asyncio.wait_for(host_process.wait(), 5)
            finally:
                provider.with_suffix(".slow.release").touch()
            for _ in range(50):
                if (await run("ls /demo.host")).isError:
                    break
                await asyncio.sleep(0.05)
            else:
                pytest.fail("Test client remained online after process exit")
            restarted = await processes.enter_async_context(
                child(*client, "run", env=env, cwd=tmp_path)
            )
            for _ in range(60):
                saved = await run("cat " + job_path + "/result")
                if not saved.isError:
                    break
                await asyncio.sleep(0.1)
            assert (
                not saved.isError and saved.content[0].text == "Local workspace sample"
            )
            if not proxy:
                state = await structured("cat " + path + "/status")
                assert state.structuredContent["status"] == "interrupted"
                diagnostic = await run("cat " + path + "/stderr")
                assert "Outcome unknown after restart" in diagnostic.content[0].text
                assert (await run("cat " + path + "/result")).isError
                assert marker.read_text() == "1"
            assert (await run(resume)).isError
            await change("rediscover", id=host, service="mail.mcp")
            assert "send_mail" not in str((await structured("ls /demo.host/mail.mcp/bin")).content)
            assert (await run("/demo.host/mail.mcp/bin/send_mail")).isError
            assert not provider.with_suffix(".sent").exists()
            fresh_page = await structured("ls /demo.host --limit 1")
            resume = (
                "ls /demo.host --limit 1 --cursor "
                + fresh_page.structuredContent["next_cursor"]
            )
            assert not (await run(resume)).isError
            owner_state = (await http.get("/admin/state")).json()
            usage = next(h["usage"] for h in owner_state["hosts"] if h["id"] == host)
            assert usage["success"] >= 5 and usage["error"] >= 1
            displayed = next(h for h in owner_state["hosts"] if h["id"] == host)
            assert displayed["inventory"]["os"] and displayed["inventory"]["arch"]
            resources = {r["path"]: r for r in displayed["inventory"]["resources"]}
            assert {"workspace", "mail.mcp", "mail.mcp/bin/read_mail"} <= resources.keys()
            locked = resources["mail.mcp/bin/send_mail"]
            assert locked["available"] and locked["local_mode"] == "deny"
            assert locked["host_restriction"] == "allow_tools"
            assert str(tmp_path) not in str(displayed["inventory"])
            assert any(r["service"] == "mail.mcp" and r["calls"] > 0 for r in displayed["services"])
            assert "grant-host" in {r["action"] for r in owner_state["history"]}
            assert key not in str(owner_state)

            await change("grant-hosts", id=key.split("_")[1], hosts=[])
            # A previously discovered PDF must not be readable after revocation.
            assert (await run("grep workspace /demo.host/workspace/*.txt /demo.host/workspace/sample.txt")).isError
            denied_page = await run(
                "cat /demo.host/workspace/scan.pdf --pages 2 --format image"
            )
            assert denied_page.isError
            assert all(block.type != "image" for block in denied_page.content)
            assert denied_page.structuredContent is None
            assert (await run(command)).isError
            assert (await run("cat " + job_path + "/result")).isError
            await change("grant-hosts", id=key.split("_")[1], hosts=[host])
            assert (await run(resume)).isError
            assert (await run("cat " + job_path + "/result")).isError
            assert not (await run("ls /demo.host")).isError
            (workspace / "sample.txt").write_text("Modified file")
            assert (await run(command)).content[0].text == "Modified file"
            valid_policy = client[2].read_bytes()
            client[2].write_text("invalid policy")
            assert (await run("ls /demo.host")).isError
            assert (await run(command)).isError
            owner_state = (await http.get("/admin/state")).json()
            after = next(h["usage"] for h in owner_state["hosts"] if h["id"] == host)
            assert after["denied"] == usage.get("denied", 0) + 4
            assert after["success"] == usage["success"] + 2
            assert after["error"] == usage["error"] + 4
            # Exercise live policy replacement and scoped requests over the real tunnel.
            client[2].write_bytes(valid_policy)

            async def expect_text():
                async with asyncio.timeout(12):
                    while True:
                        response = await run(command)
                        if not response.isError:
                            assert response.content[0].text == "Modified file"
                            return
                        await asyncio.sleep(0.1)

            await expect_text()
            for delta in ("-r", "+r"):
                await asyncio.to_thread(
                    subprocess.run, client + ["chmod", delta, "workspace/sample.txt"],
                    check=True, env=env, cwd=tmp_path,
                )
                if delta == "-r":
                    assert (await run(command)).isError
                    async with asyncio.timeout(12):
                        while (await run("ls /demo.host")).isError:
                            await asyncio.sleep(0.1)
                    assert (await run(command)).isError
                    snapshot = (await http.get("/admin/state")).json()
                    device = next(h for h in snapshot["hosts"] if h["id"] == host)
                    assert any(
                        r["path"] == "workspace/sample.txt" and "r" not in r["mode"]
                        for r in device["inventory"]["resources"]
                    )
                else:
                    await expect_text()
            for mode in ("lr", "l"):
                await change(
                    "grant-hosts", id=key.split("_")[1], hosts=[host],
                    rules={host: {"workspace": mode, "archive.mcp/bin/read_mail": "x"}},
                )
                assert (await run(command)).isError == (mode == "l")
                assert (await run("cat /demo.host/workspace/scan.pdf")).isError
                assert (await run("ls /demo.host/mail.mcp")).isError
                assert not (await run("/demo.host/archive.mcp/bin/read_mail --help")).isError
                if mode == "lr":
                    new_job = await structured("nohup " + command)
                    new_path = new_job.structuredContent["path"]
                    assert not (await run("cat " + new_path + "/status")).isError
                else:
                    assert (await run("cat " + new_path + "/status")).isError
                    assert (await run("kill " + new_path)).isError
            # Use two real API keys on the same connection to the host.
            target = "archive.mcp/bin/read_mail"
            call = f"/demo.host/{target} --message permission-check"
            calls = archive.with_suffix(".calls")
            assert displayed["tool_modes"]
            assert any(r["path"] == target and r["local_mode"] == "allow"
                       for r in displayed["inventory"]["resources"])
            await change("grant-hosts", id=key.split("_")[1], hosts=[host],
                         rules={host: {target: "ask"}})
            for line in (call, "nohup " + call, call + " | jq '.subject'"):
                blocked = await run(line)
                assert blocked.isError and "confirmation required" in blocked.content[0].text
            assert not calls.exists()
            second = await change("create-key", label="Second", hosts=[host],
                                  rules={host: {target: "x"}})
            async with (
                httpx.AsyncClient(headers={"Authorization": "Bearer " + second["key"]},
                                  trust_env=False, verify=verify) as second_chat,
                streamable_http_client(base + "/", http_client=second_chat) as (r2, w2, _),
                ClientSession(r2, w2) as session2,
            ):
                await session2.initialize()
                assert not (await session2.call_tool("minsh", {"command": call})).isError
            assert (await run(call)).isError
            await check_approvals(base, chat, key, second["key"], call, calls,
                                  change, host, target)
            await change("grant-hosts", id=key.split("_")[1], hosts=[host], rules={host: {}})
            denied = await run(call)
            assert denied.isError and "confirmation" not in denied.content[0].text
            assert calls.read_text() == "1111"
            # Switch a live provider to discovery without a tool list. The console
            # must receive its catalog before any agent can see or call it.
            client[2].write_bytes(valid_policy.replace(
                b'allow_tools = ["read_mail"]', b'discovery = "auto"'
            ))
            async with asyncio.timeout(18):
                while True:
                    data = (await http.get("/admin/state")).json()
                    device = next(h for h in data["hosts"] if h["id"] == host)
                    inventory = (device["inventory"] or {}).get("resources", [])
                    if any(r["path"] == target and r.get("discovery") == "auto" for r in inventory):
                        break
                    await asyncio.sleep(.1)
            assert any(r["path"] == "archive.mcp/bin/send_mail" for r in inventory)
            assert not archive.with_suffix(".sent").exists()
            for rule, allowed in [("x", False), ("auto-ask", False), ("auto-x", True), (None, False)]:
                await change("grant-hosts", id=key.split("_")[1], hosts=[host],
                             rules={host: {target: rule} if rule else {}})
                result = await run(call)
                assert result.isError is not allowed
                assert ("confirmation required" in result.content[0].text) == (rule == "auto-ask")
                assert (await run("/demo.host/archive.mcp/bin/send_mail")).isError
            assert calls.read_text() == "11111"
            service = next(r for r in inventory if r["path"] == "archive.mcp")
            pins = {host: {"archive.mcp": service["provider_id"]}}
            grant = dict(id=key.split("_")[1], hosts=[host], rules={}, full_access=[host])
            await change("grant-hosts", **grant)
            assert (await run(call)).isError
            await change("grant-hosts", **grant, trusted_mcp=pins)
            state = (await http.get("/admin/state")).json()
            assert next(k for k in state["keys"] if k["id"] == grant["id"])["trusted_mcp"] == pins
            assert not (await run(call)).isError
            assert "confirmation required" in (await run("/demo.host/archive.mcp/bin/list_mail")).content[0].text
            assert (await run("/demo.host/archive.mcp/bin/send_mail")).isError
            await change("grant-hosts", **grant, trusted_mcp=pins, trusted_hosts=[host])
            decisions = iter([False, True])

            async def confirm_default(ctx, params):
                assert "archive.mcp/bin/list_mail" in params.message
                return ElicitResult(action="accept", content={"confirmed": next(decisions)})

            async with (
                streamable_http_client(base + "/mcp", http_client=chat) as (r, w, _),
                ClientSession(r, w, elicitation_callback=confirm_default) as approved,
            ):
                await approved.initialize()
                for denied in (True, False):
                    result = await approved.call_tool("minsh", {"command": "/demo.host/archive.mcp/bin/list_mail"})
                    assert result.isError is denied
            assert next(decisions, None) is None
            grant.update(rules={host: {target: "auto-safe"}}, full_access=[])
            await change("grant-hosts", **grant, trusted_mcp=pins)
            assert not (await run(call)).isError
            assert (await run("/demo.host/archive.mcp/bin/list_mail")).isError
            await change("grant-hosts", **grant, trusted_mcp={host: {}})
            assert (await run(call)).isError
            assert calls.read_text() == "1111111"
            assert not archive.with_suffix(".sent").exists()
            # Stop the client before revocation. Exercise the saved credentials
            # with a valid profile so a local config error cannot pass this test.
            restarted.terminate()
            await asyncio.wait_for(restarted.wait(), 5)
            client[2].write_bytes(valid_policy)

            async def host_state():
                data = (await http.get("/admin/state")).json()
                record = next(h for h in data["hosts"] if h["id"] == host)
                return record["status"], record["runtime"]

            async with asyncio.timeout(5):
                while await host_state() != ("ACTIVE", "OFFLINE"):
                    await asyncio.sleep(0.05)
            await change("revoke-host", id=host)
            async with child(
                *client,
                "run",
                env=env,
                cwd=tmp_path,
                stdout=asyncio.subprocess.PIPE,
                stderr=asyncio.subprocess.STDOUT,
            ) as stale:
                output, _ = await asyncio.wait_for(stale.communicate(), 10)
                assert stale.returncode == 77
                assert b"tunnel credentials rejected" in output
                assert b"shell ready" not in output
            assert await host_state() == ("REVOKED", "OFFLINE")
            assert all(
                host not in k["hosts"]
                for k in (await http.get("/admin/state")).json()["keys"]
            )
            assert (await run(command)).isError
            assert "demo.host" not in str((await structured("ls /")).structuredContent)
            await change("revoke-key", id=key.split("_")[1])
            assert (await chat.post(base + "/")).status_code == 401
            if pilot:
                await pilot.backup_and_restart()
                await wait_healthy(http)
                assert (await chat.post(base + "/")).status_code == 401
                assert (await http.get("/admin/state")).status_code == 200
