"""Opt-in compatibility check for two trusted release directories on Linux."""

import asyncio
import contextlib
import hashlib
import json
import os
import platform
import socket
import sqlite3
import subprocess
import sys
import zipfile
from pathlib import Path

import httpx
import pytest
from mcp import ClientSession
from mcp.client.streamable_http import streamable_http_client

from deploy.verify import inspect_release
from tests.compose_pilot import ComposePilot
from tests.owner_support import Authenticator
from tests.test_deployment import child, local_server, owner_console, setup_package


def server_command(release, directory):
    meta, wheel = inspect_release(release)
    with zipfile.ZipFile(wheel) as package:
        package.extractall(directory)
    return meta["source_sha256"], [
        sys.executable,
        "-IB",
        "-c",
        (
            "import sys; sys.path.insert(0,sys.argv.pop(1)); "
            "from minsh_server.main import main; sys.exit(main())"
        ),
        str(directory),
    ]


async def remote_call(base, key, command):
    async with (
        httpx.AsyncClient(
            headers={"Authorization": "Bearer " + key}, trust_env=False
        ) as chat,
        streamable_http_client(base + "/", http_client=chat) as (r, w, _),
        ClientSession(r, w) as session,
    ):
        await session.initialize()
        return await session.call_tool("minsh", {"command": command})


async def check_read(base, key):
    result = await remote_call(base, key, "cat /beta.host/workspace/demo.txt")
    assert not result.isError and result.content[0].text == "Installer workspace"


@pytest.mark.asyncio
@pytest.mark.skipif(
    not os.getenv("MINSH_TEST_PREVIOUS_RELEASE")
    or (platform.system(), platform.machine()) != ("Linux", "x86_64"),
    reason="requires two trusted Linux amd64 releases",
)
async def test_upgrade_and_rollback(tmp_path):
    if not os.getenv("MINSH_TEST_RELEASE"):
        pytest.fail("MINSH_TEST_RELEASE is required for rollback")
    async with contextlib.AsyncExitStack() as lifetime:
        await exercise_rollback(tmp_path, lifetime)


@pytest.mark.asyncio
@pytest.mark.skipif(
    not os.getenv("MINSH_TEST_PREVIOUS_BUNDLE") or not os.getenv("MINSH_TEST_BUNDLE"),
    reason="requires two trusted Compose bundles",
)
async def test_compose_replacement_cleanup(tmp_path, monkeypatch):
    previous = Path(os.environ["MINSH_TEST_PREVIOUS_BUNDLE"]).resolve(strict=True)
    current = Path(os.environ["MINSH_TEST_BUNDLE"]).resolve(strict=True)
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    pilot = ComposePilot(previous, f"http://localhost:{port}", port, tmp_path)

    async def interrupt_start():
        assert pilot.ids["server"] != original
        raise RuntimeError("Interrupted replacement")

    with pytest.raises(RuntimeError, match="Interrupted replacement"):
        async with pilot.run():
            original = pilot.ids["server"]
            monkeypatch.setattr(pilot, "start_server", interrupt_start)
            await pilot.switch_server(current)
    assert not any(await pilot.resources())


async def exercise_rollback(tmp_path, lifetime):
    previous = Path(os.environ["MINSH_TEST_PREVIOUS_RELEASE"]).resolve()
    current = Path(os.environ["MINSH_TEST_RELEASE"]).resolve()
    old_id, old = server_command(previous, tmp_path / "old")
    new_id, new = server_command(current, tmp_path / "new")
    assert old_id != new_id
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    home = tmp_path / "new home"
    base = f"http://localhost:{port}"
    db = tmp_path / "state.db"
    env = {
        "HOME": str(home),
        "PATH": "/usr/bin:/bin",
        "XDG_CONFIG_HOME": str(home / ".config"),
        "XDG_STATE_HOME": str(home / ".local/state"),
        "MINSH_HOST": "127.0.0.1",
        "MINSH_PORT": str(port),
        "MINSH_PUBLIC_BASE_URL": base,
        "MINSH_DB": str(db),
        "NO_PROXY": "localhost,127.0.0.1",
    }
    installed = home / ".local/bin/minsh"
    staged = installed.parent / "next/minsh"
    backup = installed.with_name("minsh.previous")
    owner = Authenticator()
    bundles = {}
    pilot = None
    if os.getenv("MINSH_TEST_PREVIOUS_BUNDLE") or os.getenv("MINSH_TEST_BUNDLE"):
        for variable, digest in [
            ("MINSH_TEST_PREVIOUS_BUNDLE", old_id),
            ("MINSH_TEST_BUNDLE", new_id),
        ]:
            if not os.getenv(variable):
                pytest.fail(f"{variable} is required for a Compose rollback")
            bundle = Path(os.environ[variable]).resolve(strict=True)
            meta = json.loads((bundle / "server.json").read_text())
            assert meta["source_sha256"] == digest
            await ComposePilot.check_image(meta)
            bundles[digest] = bundle
        pilot = ComposePilot(bundles[old_id], base, port, tmp_path)

    def fingerprints():
        return tuple(
            hashlib.sha256((home / path).read_bytes()).digest()
            for path in (
                ".config/minsh/config.toml",
                ".local/state/minsh/device_identity.json",
                ".local/state/minsh/credentials.json",
            )
        )

    def run(*cmd):
        return subprocess.check_output(
            cmd, cwd=tmp_path, env=env, timeout=15, stderr=subprocess.PIPE
        )

    async def connected():
        async with asyncio.timeout(12):
            while True:
                data = (await http.get("/admin/state")).json()
                assert [h["id"] for h in data["hosts"]] == [host]
                if data["hosts"][0]["runtime"] == "ACTIVE":
                    return
                await asyncio.sleep(0.1)

    initial = (
        contextlib.nullcontext(await lifetime.enter_async_context(pilot.run()))
        if pilot
        else local_server(tmp_path, env, base, server=old)
    )
    async with (
        initial as link,
        httpx.AsyncClient(base_url=base, trust_env=False) as http,
    ):
        change, approve = await owner_console(http, base, owner, link)
        async with setup_package(
            previous / "install-client.sh",
            previous / "minsh-linux-amd64",
            tmp_path,
            env,
            base,
        ) as login:
            host = await approve(login, "beta")
            await connected()
            assert old_id.encode() in run(installed, "--version")
            active = (await change("create-key", label="Keep", hosts=[host]))["key"]
            revoked = (await change("create-key", label="Remove", hosts=[host]))["key"]
            await check_read(base, active)
            await check_read(base, revoked)
            original = fingerprints()

    # Keep the backup offline. The downgrade must use the live database.
    snapshot = tmp_path / "prior.db"
    if pilot:
        await pilot.backup(snapshot)
    else:
        run(
            sys.executable,
            "-IB",
            Path(__file__).parents[1] / "deploy/check-upgrade.py",
            "--database",
            db,
            "--backup",
            snapshot,
        )
    with contextlib.closing(
        sqlite3.connect(snapshot.as_uri() + "?mode=ro", uri=True)
    ) as copy:
        assert copy.execute("PRAGMA integrity_check").fetchall() == [("ok",)]
        assert copy.execute(
            "SELECT COUNT(*) FROM minsh_auth_keys WHERE revoked_at IS NULL"
        ).fetchone() == (2,)
    checksum = hashlib.sha256(snapshot.read_bytes()).digest()
    run("sh", current / "install-client.sh", "--stage")
    assert new_id.encode() in run(staged, "--version")
    assert old_id.encode() in run(installed, "--version")
    run(staged, "config", "validate")
    backup.hardlink_to(installed)
    staged.replace(installed)

    for command, digest in [(new, new_id), (old, old_id)]:
        if digest == old_id:
            backup.replace(installed)
        assert digest.encode() in run(installed, "--version")
        if pilot:
            await pilot.switch_server(bundles[digest])
            server = contextlib.nullcontext()
        else:
            assert digest.encode() in run(*command, "--version")
            server = child(*command, "start", env=env, cwd=tmp_path)
        async with (
            server,
            httpx.AsyncClient(base_url=base, trust_env=False) as http,
        ):
            change, _ = await owner_console(http, base, owner)
            async with child(installed, "run", env=env, cwd=home):
                await connected()
                await check_read(base, active)
                if digest == new_id:
                    await check_read(base, revoked)
                    await change("revoke-key", id=revoked.split("_")[1])
                async with httpx.AsyncClient(trust_env=False) as chat:
                    rejected = await chat.post(
                        base + "/", headers={"Authorization": "Bearer " + revoked}
                    )
                    assert rejected.status_code == 401
                await check_read(base, active)
        assert fingerprints() == original
        assert hashlib.sha256(snapshot.read_bytes()).digest() == checksum
