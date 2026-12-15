"""Opt-in real Linux service test in a disposable user manager."""

import asyncio
import contextlib
import hashlib
import os
import secrets
import shlex
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path

import httpx
import pytest

from tests.owner_support import Authenticator
from tests.test_deployment import child, local_server, owner_console, setup_package
from tests.test_rollback import check_read, remote_call, server_command


@contextlib.asynccontextmanager
async def private_manager(home, units, scope):
    with tempfile.TemporaryDirectory(prefix="minsh-user-") as runtime:
        empty = Path(runtime) / "empty"
        empty.mkdir()
        env = {
            "PATH": "/usr/bin:/bin",
            "LANG": "C",
            "HOME": str(home),
            "XDG_CONFIG_HOME": str(home / ".config"),
            "XDG_STATE_HOME": str(home / ".local/state"),
            "XDG_RUNTIME_DIR": runtime,
            "DBUS_SESSION_BUS_ADDRESS": f"unix:path={runtime}/bus",
            "DBUS_SYSTEM_BUS_ADDRESS": f"unix:path={runtime}/no-system-bus",
            "SYSTEMD_UNIT_PATH": str(units),
            "SYSTEMD_GENERATOR_PATH": str(empty),
            "SYSTEMD_ENVIRONMENT_GENERATOR_PATH": str(empty),
        }

        def run(*cmd):
            result = subprocess.run(
                cmd,
                cwd=home,
                env=env,
                timeout=15,
                text=True,
                capture_output=True,
                check=False,
            )
            if result.returncode:
                raise RuntimeError(f"{cmd[-1]} failed: {result.stderr.strip()}")
            return result.stdout.strip()

        async with child(
            "/usr/lib/systemd/systemd", "--user", cwd=home, env=env
        ) as process:
            async with asyncio.timeout(10):
                while not (Path(runtime) / "systemd/private").is_socket():
                    if process.returncode is not None:
                        raise RuntimeError("Private user manager failed to start")
                    await asyncio.sleep(0.05)
            ctl = ["systemctl", "--user"]
            unit_path = run(*ctl, "show", "-p", "UnitPath", "--value")
            group = run(*ctl, "show", "-p", "ControlGroup", "--value")
            if shlex.split(unit_path) != [str(units)] or not group.endswith(
                "/" + scope
            ):
                raise RuntimeError(
                    f"Refusing unexpected manager {unit_path!r} in {group!r}"
                )
            try:
                yield run
            finally:
                run(*ctl, "exit")
                await asyncio.wait_for(process.wait(), 10)


@pytest.mark.skipif(
    os.getenv("MINSH_TEST_SYSTEMD") != "1",
    reason="requires a Linux user manager and delegation",
)
def test_user_service(tmp_path):
    if not os.getenv("MINSH_TEST_RELEASE"):
        pytest.fail("MINSH_TEST_RELEASE is required for service verification")
    release = Path(os.environ["MINSH_TEST_RELEASE"]).resolve()
    # The login manager only delegates a unique transient scope. The service
    # itself belongs to a second manager with a private socket and unit path.
    scope = "minsh-check-" + secrets.token_hex(12) + ".scope"

    def outer_state():
        return subprocess.check_output(
            ["systemctl", "--user", "show", "-p", "LoadState", "--value", scope],
            text=True,
            timeout=5,
        ).strip()

    if outer_state() != "not-found":
        raise RuntimeError("Test scope already exists")
    try:
        subprocess.run(
            [
                "systemd-run",
                "--user",
                "--scope",
                "--collect",
                "--expand-environment=no",
                "--unit=" + scope,
                "--property=Delegate=yes",
                "unshare",
                "--user",
                "--map-current-user",
                "--pid",
                "--fork",
                "--kill-child",
                "--mount-proc",
                "env",
                "-i",
                "PATH=/usr/bin:/bin",
                "HOME=" + str(tmp_path),
                sys.executable,
                "-B",
                "-m",
                "tests.test_systemd",
                tmp_path,
                release,
                scope,
            ],
            cwd=Path(__file__).parents[1],
            check=True,
            timeout=100,
        )
    finally:
        deadline = time.monotonic() + 10
        while outer_state() != "not-found":
            if time.monotonic() >= deadline:
                raise RuntimeError(f"Temporary scope still present: {scope}")
            time.sleep(0.1)


async def exercise(tmp_path, release, scope):
    if os.getpid() != 1 or not Path("/proc/self/cgroup").read_text().strip().endswith(
        "/" + scope
    ):
        raise RuntimeError(
            "The test requires its own PID namespace and delegated scope"
        )
    source, command = server_command(release, tmp_path / "server")
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    base = f"http://localhost:{port}"
    env = {
        "PATH": "/usr/bin:/bin",
        "MINSH_HOST": "127.0.0.1",
        "MINSH_PORT": str(port),
        "MINSH_PUBLIC_BASE_URL": base,
        "MINSH_DB": str(tmp_path / "state.db"),
        "NO_PROXY": "localhost,127.0.0.1",
    }
    home = tmp_path / "new home"
    binary = home / ".local/bin/minsh"
    units = home / ".config/systemd/user"
    unit = units / "minsh.service"
    enabled = units / "default.target.wants/minsh.service"
    service = [binary, "service"]

    def profile():
        paths = (
            home / ".config/minsh/config.toml",
            home / ".local/state/minsh/device_identity.json",
            home / ".local/state/minsh/credentials.json",
        )
        return [
            (p.stat().st_mode & 0o777, hashlib.sha256(p.read_bytes()).digest())
            for p in paths
        ]

    async def expect(state):
        async with asyncio.timeout(10):
            while True:
                data = (await http.get("/admin/state")).json()
                assert [h["id"] for h in data["hosts"]] == [host]
                if data["hosts"][0]["runtime"] == state:
                    return
                await asyncio.sleep(0.1)

    async with (
        local_server(tmp_path, env, base, server=command) as link,
        httpx.AsyncClient(base_url=base, trust_env=False) as http,
    ):
        change, approve = await owner_console(http, base, Authenticator(), link)
        async with setup_package(
            release / "install-client.sh",
            release / "minsh-linux-amd64",
            tmp_path,
            env,
            base,
        ) as login:
            host = await approve(login, "beta")
            await expect("ACTIVE")
            key = (await change("create-key", label="Service test", hosts=[host]))[
                "key"
            ]
            await check_read(base, key)
            saved = profile()
        await expect("OFFLINE")
        assert all(mode == 0o600 for mode, _ in saved)
        units.mkdir(parents=True)
        for name in (
            "basic.target",
            "default.target",
            "sockets.target",
            "timers.target",
            "paths.target",
            "app.slice",
            "shutdown.target",
            "exit.target",
            "systemd-exit.service",
        ):
            (units / name).symlink_to("/usr/lib/systemd/user/" + name)

        async with private_manager(home, units, scope) as run:
            assert source in run(binary, "--version")
            assert run(*service, "status").splitlines()[0].split(":", 1)[1].strip() == "not installed"
            run(*service, "install")
            assert unit.is_file() and (unit.stat().st_mode & 0o777) == 0o600
            definition = unit.read_bytes()
            run(
                binary,
                "--config",
                ".config/minsh/config.toml",
                "--state-dir",
                ".local/state/minsh",
                "service",
                "install",
            )
            assert unit.read_bytes() == definition
            assert enabled.is_symlink() and enabled.samefile(unit)
            assert run(*service, "status").splitlines()[0].split(":", 1)[1].strip() == "stopped (inactive)"
            run(*service, "start")
            await expect("ACTIVE")
            status = dict(line.split(": ", 1) for line in run(*service, "status").splitlines())
            assert status["Service"].strip() == "running"
            assert status["Tunnel"].strip() == "connected"
            assert source in status["Version"]
            await check_read(base, key)
            run(*service, "restart")
            await expect("ACTIVE")
            await check_read(base, key)
            run(*service, "stop")
            await expect("OFFLINE")
            assert run(*service, "status").splitlines()[0].split(":", 1)[1].strip() == "stopped (inactive)"

        # A fresh user session must start the enabled unit without a CLI start.
        async with private_manager(home, units, scope) as run:
            await expect("ACTIVE")
            status = dict(line.split(": ", 1) for line in run(*service, "status").splitlines())
            assert status["Service"].strip() == "running"
            assert status["Tunnel"].strip() == "connected"
            assert source in status["Version"]
            await check_read(base, key)
            job = await remote_call(
                base, key, "nohup cat /beta.host/workspace/demo.txt --json"
            )
            result_path = "cat " + job.structuredContent["path"] + "/result"
            async with asyncio.timeout(5):
                while (result := await remote_call(base, key, result_path)).isError:
                    await asyncio.sleep(0.1)
            assert result.content[0].text == "Installer workspace"
            await change("revoke-host", id=host)
            await expect("OFFLINE")

            def prop(name):
                return run(
                    "systemctl",
                    "--user",
                    "show",
                    "-p",
                    name,
                    "--value",
                    "minsh.service",
                )

            async with asyncio.timeout(10):
                while prop("MainPID") != "0":
                    await asyncio.sleep(0.1)
            state = prop("SubState"), prop("ExecMainStatus"), prop("NRestarts")
            if state != ("failed", "77", "0"):
                raise RuntimeError(
                    f"Unexpected service state after revocation: {state}"
                )
            assert "tunnel credentials rejected" in run(*service, "status")
            assert profile() == saved
            # Reuse the same host identity, with fresh approval and a new token.
            async with child(
                binary,
                "login",
                cwd=home,
                env={**env, "HOME": str(home)},
                stdout=asyncio.subprocess.PIPE,
            ) as login:
                assert await approve(login, "beta") == host
                assert await asyncio.wait_for(login.wait(), 10) == 0
            renewed = profile()
            assert renewed[0] == saved[0] and renewed[2] != saved[2]
            run(*service, "start")
            await expect("ACTIVE")
            assert (await remote_call(base, key, "ls /beta.host")).isError
            await change("grant-hosts", id=key.split("_")[1], hosts=[host])
            await check_read(base, key)
            assert (await remote_call(base, key, result_path)).isError
            run(*service, "uninstall")
            await expect("OFFLINE")
            assert run(*service, "status").splitlines()[0].split(":", 1)[1].strip() == "not installed"
            assert not os.path.lexists(unit) and not os.path.lexists(enabled)
        assert profile() == renewed


if __name__ == "__main__":
    asyncio.run(exercise(Path(sys.argv[1]), Path(sys.argv[2]), sys.argv[3]))
