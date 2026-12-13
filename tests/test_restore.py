"""An offline snapshot must never bring old authorizations back online."""

import asyncio
import os
import socket
import sqlite3
import subprocess
import sys
from contextlib import closing
from pathlib import Path

import httpx
import pytest

from minsh_server.auth.owner import OwnerError
from minsh_server.config import Settings
from minsh_server.database import database_lock, restore
from minsh_server.main import main
from minsh_server.models import DeviceMetadata
from minsh_server.storage import ApiKeyStore, DeviceStore
from tests.compose_pilot import ComposePilot, interactive_restore
from tests.enrollment_support import create_new_enrollment
from tests.owner_support import ORIGIN, Authenticator, approve, finish, post, setup
from tests.test_admin import console, start, state

BACKUP = Path(__file__).parents[1] / "deploy/check-upgrade.py"


def snapshot(source, backup):
    subprocess.run(
        [sys.executable, "-IB", BACKUP, "--database", source, "--backup", backup],
        check=True,
        capture_output=True,
        timeout=10,
    )


@pytest.mark.asyncio
async def test_restore_command(tmp_path):
    tmp_path.chmod(0o700)
    original = str(tmp_path / "original.db")
    copy = tmp_path / "before.db"
    async with console(original) as (client, _):
        auth = await setup(client, original)
        old = (await post(client, "create-key", label="Existing")).json()["key"]
        session = client.cookies.get("minsh-local")
    snapshot(original, copy)
    if bundle := os.environ.get("MINSH_TEST_BUNDLE"):
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        base = f"http://localhost:{port}"
        gateway = ComposePilot(Path(bundle), base, port, tmp_path, restore=True)
        async with (
            gateway.run(snapshot=copy, phrase=auth.phrase) as link,
            httpx.AsyncClient(
                base_url=base,
                trust_env=False,
                headers={"Origin": base, "X-Minsh": "1"},
                cookies={"minsh-local": session},
            ) as client,
        ):
            for _ in range(120):
                try:
                    if (await client.get("/health")).status_code == 200:
                        break
                except httpx.TransportError:
                    pass
                await asyncio.sleep(0.1)
            assert (await state(client))["mode"] == "locked"
            res = await client.post(
                "/admin/begin", json={"purpose": "setup", "link": link, "label": "New"}
            )
            flow = res.json()
            signed = Authenticator().sign(flow["options"], origin=base)
            assert (
                await client.post(
                    "/admin/finish",
                    json={"link": link, "flow": flow["flow"], "credential": signed},
                )
            ).status_code == 200
            assert (
                await client.post("/", headers={"Authorization": "Bearer " + old})
            ).status_code == 401
        return
    target = str(tmp_path / "new.db")
    env = {"PATH": "/usr/bin:/bin", "MINSH_DB": target, "MINSH_PUBLIC_BASE_URL": ORIGIN}
    terminal = await asyncio.to_thread(
        interactive_restore,
        [Path(sys.executable).parent / "minsh-server", "restore", "--backup", copy],
        auth.phrase,
        env=env,
        cwd=tmp_path,
    )
    link = terminal.split(ORIGIN + "/admin#")[1].split()[0]
    async with console(target) as (client, _):
        client.cookies.set("minsh-local", session)
        assert (await state(client))["mode"] == "locked"
        flow = await start(client, "setup", link=link, label="New")
        assert (await finish(client, Authenticator(), flow, link)).status_code == 200
        assert not await ApiKeyStore(target).authenticate(old)


@pytest.mark.asyncio
async def test_old_snapshot_requires_fresh_authorization(tmp_path):
    tmp_path.chmod(0o700)
    original, copy = str(tmp_path / "source.db"), tmp_path / "backup.db"
    target = str(tmp_path / "restored.db")
    config = Settings(database_path=target)
    async with console(original) as (client, _):
        old = await setup(client, original)
        cookies = client.cookies
        devices = DeviceStore(original)
        realm = await devices.get_realm_id()
        invite, _ = await create_new_enrollment(
            devices, device=DeviceMetadata(name="Workstation")
        )
        await approve(client, invite.user_code)
        host, token = await devices.issue_access_token(invite.device_code)
        raw = (
            await post(client, "create-key", label="Prior", hosts=[host.connector_id])
        ).json()["key"]
        principal = await ApiKeyStore(original).authenticate(raw)
        assert principal and await devices.authenticate_tunnel(host.tunnel_id, token)
        await ApiKeyStore(original).count(host.connector_id, "success")
        pending, _ = await create_new_enrollment(devices)
        await approve(client, pending.user_code)
        await asyncio.to_thread(snapshot, original, copy)
        # Revoke after the snapshot. No later revocation log is available at restore time.
        assert (
            await post(client, "revoke-host", id=host.connector_id)
        ).status_code == 200
        assert (
            await post(client, "revoke-key", id=raw.split("_")[1])
        ).status_code == 200
        assert not await ApiKeyStore(original).authenticate(raw)
    before = copy.read_bytes()
    with pytest.raises(OwnerError, match="Invalid recovery"):
        await restore(config, copy, "not the phrase")
    assert not Path(target).exists()
    assert not list(tmp_path.glob(".minsh-restore-*"))
    link = (await restore(config, copy, old.phrase)).split("#")[1]
    assert before == copy.read_bytes()
    assert Path(target).stat().st_mode & 0o777 == 0o600
    db_before = Path(target).read_bytes()
    with pytest.raises(OwnerError, match="new database"):
        await restore(config, copy, old.phrase)
    assert db_before == Path(target).read_bytes()
    restored = DeviceStore(target)
    assert await restored.get_realm_id() == realm
    assert not await ApiKeyStore(target).authenticate(raw)
    assert not await restored.authenticate_tunnel(host.tunnel_id, token)
    assert not await restored.lookup_device_code(pending.device_code)
    async with console(target) as (client, _):
        client.cookies.update(cookies)
        assert (await state(client))["mode"] == "locked"
        assert (await post(client, "begin", purpose="login")).status_code == 403
        fresh = Authenticator()
        flow = await start(client, "setup", link=link, label="Restored")
        assert (await finish(client, fresh, flow, link)).status_code == 200
        assert (
            await post(client, "begin", purpose="setup", label="Replay", link=link)
        ).status_code == 403
        assert (await finish(client, old, await start(client))).status_code == 403
        current = await state(client)
        assert current["hosts"][0]["id"] == host.connector_id
        assert current["hosts"][0]["status"] == "REVOKED"
        assert current["hosts"][0]["usage"]["success"] == 1
        new = (await post(client, "create-key", label="New")).json()["key"]
        assert (await ApiKeyStore(target).authenticate(new)).id == principal.id
        assert not await ApiKeyStore(target).authenticate(raw)
        assert not await restored.authenticate_tunnel(host.tunnel_id, token)
    with closing(sqlite3.connect(target)) as db:
        assert db.execute("SELECT COUNT(*) FROM minsh_host_grants").fetchone() == (0,)


@pytest.mark.asyncio
async def test_restore_refuses_unsafe_or_incomplete_state(tmp_path):
    tmp_path.chmod(0o700)
    target = tmp_path / "target"
    cfg = Settings(database_path=str(target))
    backup = tmp_path / "backup"
    backup.write_bytes(b"corrupt")
    backup.chmod(0o600)
    with pytest.raises(OwnerError, match="Restore failed"):
        await restore(cfg, backup, "unused")
    backup.unlink()
    with closing(sqlite3.connect(backup)) as db:
        db.execute("CREATE TABLE mux_metadata(key TEXT)")
    backup.chmod(0o600)
    with pytest.raises(OwnerError, match="complete MINSH"):
        await restore(cfg, backup, "unused")
    backup.chmod(0o644)
    with pytest.raises(OwnerError, match="private regular"):
        await restore(cfg, backup, "unused")
    backup.chmod(0o600)
    link = tmp_path / "link"
    link.symlink_to(backup)
    with pytest.raises(OwnerError, match="Restore failed"):
        await restore(cfg, link, "unused")
    with (
        database_lock(str(target), restoring=True),
        pytest.raises(OwnerError, match="Stop the server"),
    ):
        await restore(cfg, backup, "unused")
    for suffix in ("-wal", "-shm", "-journal"):
        side = Path(str(target) + suffix)
        side.write_bytes(b"preserve")
        with pytest.raises(OwnerError, match="new database"):
            await restore(cfg, backup, "unused")
        assert side.read_bytes() == b"preserve"
        side.unlink()
    assert not target.exists()


@pytest.mark.parametrize(
    "args",
    [
        ["restore"],
        ["restore", "--backup", "source", "--reason", "lost"],
        ["restore", "--backup", "source", "--wipe"],
        ["init", "--backup", "source"],
        ["restore", "--backup", "source", "--reset-devices"],
    ],
)
def test_restore_cli_rejects_mixed_operations(args):
    with pytest.raises(SystemExit) as exc:
        main(args)
    assert exc.value.code == 2
