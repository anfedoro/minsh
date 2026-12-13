"""Opt-in loopback check of a built MINSH image. No host files or volumes."""

import asyncio
import contextlib
import re
import secrets


async def docker(*args, env=None):
    proc = await asyncio.create_subprocess_exec(
        "docker", *args, stdout=asyncio.subprocess.PIPE, env=env
    )
    try:
        out, _ = await asyncio.wait_for(proc.communicate(), 30)
    finally:
        if proc.returncode is None:
            proc.kill()
            await proc.wait()
    if proc.returncode:
        raise RuntimeError(f"Docker {args[0]} failed")
    return out.decode().strip()


@contextlib.asynccontextmanager
async def docker_pilot(image, base, port):
    """Run the actual entry point in a read-only container with temporary state."""
    if not re.fullmatch(r"sha256:[0-9a-f]{64}", image):
        raise ValueError("MINSH_TEST_IMAGE must be a full local image ID")
    name = "minsh-pilot-" + secrets.token_hex(12)
    label = "minsh.pilot=" + name
    selector = [
        "container",
        "ls",
        "--all",
        "--quiet",
        "--no-trunc",
        "--filter",
        "label=" + label,
    ]
    cid = None
    attached = None
    drain = None
    if await docker(*selector):
        raise RuntimeError("Pilot label already in use")
    try:
        cid = await docker(
            "container",
            "create",
            "--pull=never",
            "--rm",
            "--user=10001:10001",
            "--name",
            name,
            "--label",
            label,
            "--log-driver=none",
            "--tty",
            "--init",
            "--read-only",
            "--security-opt=no-new-privileges",
            "--cap-drop=ALL",
            "--tmpfs",
            "/tmp:mode=1777,noexec,nosuid,nodev",
            "--tmpfs",
            "/var/lib/minsh:uid=10001,gid=10001,mode=0700,noexec,nosuid,nodev",
            "-p",
            f"127.0.0.1:{port}:3600",
            "-e",
            "MINSH_PUBLIC_BASE_URL=" + base,
            image,
            "--init",
        )
        if await docker(*selector) != cid:
            raise RuntimeError("Unexpected pilot container identity")
        print(f"Pilot container {cid} image {image} label {label}", flush=True)
        attached = await asyncio.create_subprocess_exec(
            "docker",
            "container",
            "start",
            "-a",
            cid,
            stdout=asyncio.subprocess.PIPE,
            stderr=asyncio.subprocess.STDOUT,
        )
        # The owner link is consumed only in memory. Never print the terminal.
        async with asyncio.timeout(25):
            while line := await attached.stdout.readline():
                if (base + "/admin#").encode() in line:
                    link = line.decode().split(base + "/admin#", 1)[1].strip()
                    break
            else:
                raise RuntimeError("Owner initialization did not complete")

        async def discard():
            while await attached.stdout.read(8192):
                pass

        drain = asyncio.create_task(discard())
        yield link
    finally:
        current = await docker(*selector)
        if current:
            if (
                current != cid
                or await docker("inspect", "--format", "{{.Image}}", current) != image
            ):
                raise RuntimeError("Cannot verify pilot identity for cleanup")
            await docker("container", "stop", "--time", "8", current)
            for _ in range(50):
                if not await docker(*selector):
                    break
                await asyncio.sleep(0.1)
            if await docker(*selector) == current:
                await docker("container", "rm", current)
        if attached:
            await asyncio.wait_for(attached.wait(), 10)
        if drain:
            await drain
        if await docker(*selector):
            raise RuntimeError("Pilot container still present")
        print(f"Verified cleanup of {name}", flush=True)
