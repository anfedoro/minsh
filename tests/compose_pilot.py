"""Opt-in Compose check of a trusted, unpacked server bundle on a local daemon."""

import asyncio
import contextlib
import ipaddress
import json
import os
import pty
import re
import secrets
import select
import shutil
import subprocess
import time

from deploy.verify import checksums
from tests.docker_pilot import docker


def interactive_restore(command, phrase, *, env, cwd):
    """Wait for a private recovery prompt. Never expose the terminal or secret."""
    master, slave = pty.openpty()
    try:
        with subprocess.Popen(
            command,
            stdin=slave,
            stdout=slave,
            stderr=slave,
            env=env,
            cwd=cwd,
            start_new_session=True,
        ) as proc:
            data = b""
            sent = False
            deadline = time.monotonic() + 25
            try:
                while time.monotonic() < deadline:
                    if select.select([master], [], [], 0.1)[0]:
                        data += os.read(master, 4096)
                        if not sent and b"Recovery passphrase:" in data:
                            os.write(master, phrase.encode() + b"\n")
                            sent = True
                    elif proc.poll() is not None:
                        if not sent or proc.returncode or phrase.encode() in data:
                            raise RuntimeError("Private restore command failed")
                        return data.decode()
                raise TimeoutError("Restore timed out")
            finally:
                if proc.poll() is None:
                    proc.kill()
    finally:
        os.close(master)
        os.close(slave)


class ComposePilot:
    def __init__(self, bundle, base, port, tmp, *, restore=False):
        checksums(bundle)
        self.meta = json.loads((bundle / "server.json").read_text())
        self.image = self.meta["image_id"]
        self.server_meta = self.meta
        self.name = "minsh-check-" + secrets.token_hex(10)
        self.base = base
        self.port = port
        self.env = {
            k: v
            for k, v in os.environ.items()
            if not k.startswith(("COMPOSE_", "MINSH_"))
        }
        self.env.update(
            COMPOSE_DISABLE_ENV_FILE="1",
            MINSH_PUBLIC_BASE_URL=base,
            MINSH_PORT=str(port),
        )
        root = tmp / self.name
        root.mkdir()
        self.root = root
        shutil.copyfile(bundle / "compose.yaml", root / "compose.yaml")
        # Give init the same terminal as an interactive 'compose run'. Precreate
        # the offline backup job so every container ID is known before start.
        (root / "test.json").write_text(
            json.dumps(
                {
                    "services": {
                        "admin": {"tty": True, "stdin_open": True, "command": ["init"]},
                        "backup": {
                            "extends": {"file": "compose.yaml", "service": "admin"},
                            "entrypoint": ["python", "/opt/minsh/check-upgrade.py"],
                            "command": ["--backup", "/var/lib/minsh/backup.db"],
                        },
                    }
                }
            )
        )
        self.compose = [
            "compose",
            "-p",
            self.name,
            "-f",
            str(root / "compose.yaml"),
            "-f",
            str(root / "test.json"),
            "--profile",
            "admin",
        ]
        if restore:
            stage = root / "restore.json"
            stage.write_text(
                json.dumps(
                    {
                        "services": {
                            "admin": {
                                "command": [
                                    "restore",
                                    "--backup",
                                    "/var/lib/minsh/restore.db",
                                ]
                            },
                            "stage": {
                                "extends": {"file": "compose.yaml", "service": "admin"},
                                "stdin_open": True,
                                "entrypoint": ["sh", "-c"],
                                "command": [
                                    "umask 077; set -C; head -c ${MINSH_TEST_COPY_BYTES} > /var/lib/minsh/restore.db"
                                ],
                            },
                        }
                    }
                )
            )
            self.compose.extend(["-f", str(stage)])
        if subnet := os.environ.get("MINSH_TEST_SUBNET"):
            network = ipaddress.IPv4Network(subnet)
            if not network.is_private or network.prefixlen != 28:
                raise ValueError("Use an unused private /28 for MINSH_TEST_SUBNET")
            override = root / "network.json"
            override.write_text(
                json.dumps(
                    {
                        "networks": {
                            "default": {"ipam": {"config": [{"subnet": str(network)}]}}
                        }
                    }
                )
            )
            self.compose.extend(["-f", str(override)])
        self.ids = {}

    async def resources(self):
        selector = ["--filter", "label=com.docker.compose.project=" + self.name]
        containers = await docker("container", "ls", "-aq", "--no-trunc", *selector)
        networks = await docker("network", "ls", "-q", "--no-trunc", *selector)
        volumes = await docker("volume", "ls", "-q", *selector)
        return (
            set(containers.splitlines()),
            set(networks.splitlines()),
            set(volumes.splitlines()),
        )

    async def record(self):
        containers, networks, volumes = await self.resources()
        if volumes - {self.name + "_state"} or len(networks) > 1:
            raise RuntimeError("Unexpected Compose resources")
        units = {}
        for cid in containers:
            data = json.loads(await docker("container", "inspect", cid))[0]
            key = data["Config"]["Labels"]["com.docker.compose.service"]
            expected = self.server_meta["image_id"] if key == "server" else self.image
            if (
                data["Image"] != expected
                or key not in {"admin", "server", "backup", "stage"}
                or key in units
            ):
                raise RuntimeError("Unexpected Compose container")
            units[key] = cid
        return units, networks, volumes

    @staticmethod
    async def check_image(meta):
        if not re.fullmatch("sha256:[0-9a-f]{64}", meta["image_id"]):
            raise ValueError("Invalid image ID")
        if (
            await docker("image", "inspect", "--format", "{{.Id}}", meta["image"])
            != meta["image_id"]
        ):
            raise ValueError("Load the matching server image first")

    @staticmethod
    async def checked_settings(cid):
        data = json.loads(await docker("container", "inspect", cid))[0]
        host = data["HostConfig"]
        security = set(host.get("SecurityOpt") or [])
        if (
            data["Config"].get("User") != "10001:10001"
            or host["Privileged"]
            or host.get("CapAdd")
            or "ALL" not in (host.get("CapDrop") or [])
            or not host["ReadonlyRootfs"]
            or not security.intersection({"no-new-privileges", "no-new-privileges:true"})
        ):
            raise RuntimeError("Unsafe pilot process permissions")
        return data

    async def start_server(self):
        cid = self.ids["server"]
        data = await self.checked_settings(cid)
        if data["HostConfig"]["PortBindings"] != {
            "3600/tcp": [{"HostIp": "127.0.0.1", "HostPort": str(self.port)}]
        }:
            raise RuntimeError("Unsafe pilot port mapping")
        if not any(
            mount["Type"] == "volume"
            and mount.get("Name") == self.name + "_state"
            and mount["Destination"] == "/var/lib/minsh"
            for mount in data["Mounts"]
        ):
            raise RuntimeError("Missing pilot state volume")
        await docker("start", cid)
        version = await docker(
            "exec", "--user", "10001:10001", cid,
            "/opt/minsh/.venv/bin/minsh-server", "--version"
        )
        meta = self.server_meta
        if (
            version
            != f"minsh-server {meta['version']} (source sha256:{meta['source_sha256']})"
        ):
            raise RuntimeError("Incorrect server version")

    @contextlib.asynccontextmanager
    async def run(self, *, snapshot=None, phrase=None):
        await self.check_image(self.meta)
        if any(await self.resources()):
            raise RuntimeError("Unexpected existing Compose project")
        print(f"Pilot project {self.name} image {self.image}", flush=True)
        tracked = False
        try:
            if snapshot is not None:
                # Precreated containers keep stdin open after docker start -ai.
                self.env["MINSH_TEST_COPY_BYTES"] = str(snapshot.stat().st_size)
            await docker(
                *self.compose, "create", "--no-build", "--pull", "never", env=self.env
            )
            self.ids, self.networks, self.volumes = await self.record()
            tracked = True
            print(f"Created {self.ids} {self.networks} {self.volumes}", flush=True)
            expected = {"server", "backup", "admin"}
            if snapshot is not None:
                expected.add("stage")
            if (
                set(self.ids) != expected
                or len(self.volumes) != 1
                or len(self.networks) != 1
            ):
                raise RuntimeError("Incomplete test stack")
            for key, cid in self.ids.items():
                if key == "server":
                    continue
                host = (await self.checked_settings(cid))["HostConfig"]
                if host["NetworkMode"] != "none" or host["LogConfig"]["Type"] != "none":
                    raise RuntimeError("Unsafe admin settings")
            if snapshot is None:
                terminal = await docker("start", "-a", self.ids["admin"])
            else:
                with snapshot.open("rb") as f:
                    await asyncio.to_thread(
                        subprocess.run,
                        ["docker", "start", "-ai", self.ids["stage"]],
                        stdin=f,
                        check=True,
                        timeout=20,
                    )
                terminal = await asyncio.to_thread(
                    interactive_restore,
                    ["docker", "start", "-ai", self.ids["admin"]],
                    phrase,
                    env=self.env,
                    cwd=snapshot.parent,
                )
            marker = self.base + "/admin#"
            if marker not in terminal:
                raise RuntimeError("Missing owner link")
            link = terminal.split(marker, 1)[1].split()[0]
            del terminal
            await self.start_server()
            yield link
        finally:
            remaining = await self.record()
            if tracked and remaining != (self.ids, self.networks, self.volumes):
                raise RuntimeError(f"Unexpected change in {self.name}, cleanup stopped")
            units, networks, volumes = remaining
            for cid in units.values():
                if (
                    await docker("inspect", "--format", "{{.State.Running}}", cid)
                    == "true"
                ):
                    await docker("stop", "--time", "8", cid)
                await docker("container", "rm", cid)
            for net in networks:
                await docker("network", "rm", net)
            for vol in volumes:
                await docker("volume", "rm", vol)
            if any(await self.resources()):
                raise RuntimeError("Test stack still present")
            print(f"Verified cleanup of {self.name}", flush=True)

    async def backup(self, destination=None):
        await docker("stop", "--time", "8", self.ids["server"])
        result = await docker("start", "-a", self.ids["backup"])
        if "Private backup verified" not in result:
            raise RuntimeError("Backup failed")
        if destination is not None:
            if destination.exists() or destination.is_symlink():
                raise FileExistsError(destination)
            await docker(
                *self.compose,
                "cp",
                "server:/var/lib/minsh/backup.db",
                str(destination),
                env=self.env,
            )
            if not destination.is_file() or destination.stat().st_mode & 0o077:
                raise RuntimeError("Expected a private exported backup")

    async def backup_and_restart(self):
        await self.backup()
        await docker("start", self.ids["server"])

    async def restart(self):
        if await self.record() != (self.ids, self.networks, self.volumes):
            raise RuntimeError("Unexpected project change before restart")
        await docker("stop", "--time", "8", self.ids["server"])
        await self.start_server()

    async def switch_server(self, bundle):
        """Replace only the test server, keeping its Compose project and live state."""
        checksums(bundle)
        meta = json.loads((bundle / "server.json").read_text())
        await self.check_image(meta)
        if await self.record() != (self.ids, self.networks, self.volumes):
            raise RuntimeError("Unexpected project change before upgrade")
        old = self.ids["server"]
        await docker("stop", "--time", "8", old)
        await docker("container", "rm", old)
        del self.ids["server"]
        self.server_meta = meta
        shutil.copyfile(bundle / "compose.yaml", self.root / "compose.yaml")
        try:
            await docker(
                *self.compose,
                "create",
                "--no-build",
                "--pull",
                "never",
                "server",
                env=self.env,
            )
        finally:
            units, networks, volumes = await self.record()
            cid = units.pop("server", None)
            if (units, networks, volumes) != (self.ids, self.networks, self.volumes):
                raise RuntimeError("Unexpected resources after server replacement")
            if cid:
                self.ids["server"] = cid
                print(
                    f"Created {{'server': '{cid}'}} image {meta['image_id']}",
                    flush=True,
                )
        await self.start_server()
