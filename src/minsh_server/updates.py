"""Owner-only client maintenance. Each check belongs to one live tunnel."""

import asyncio
import re
import secrets
from time import monotonic

from fastapi import HTTPException

RELEASE = re.compile(r"(?:0|[1-9][0-9]{0,8})(?:\.(?:0|[1-9][0-9]{0,8})){2}")
ERRORS = {
    "busy", "disabled", "network", "channel", "signature", "changed",
    "platform", "backup", "download", "checksum", "config", "install",
    "install_directory", "install_binary", "install_owner",
}


def release(value):
    return isinstance(value, str) and RELEASE.fullmatch(value)


def newer(target, current):
    return bool(release(target) and release(current)) and (
        tuple(map(int, target.split("."))) > tuple(map(int, current.split(".")))
    )


class ClientUpdate:
    def __init__(self, hello=None):
        data = hello if isinstance(hello, dict) else {}
        version = data.get("version")
        self.version = version if isinstance(version, str) and re.fullmatch(
            r"[a-zA-Z0-9.+_-]{1,48}", version
        ) else ""
        self.status = "idle" if type(data.get("updates")) is int and data["updates"] == 1 else "legacy"
        self.target = ""
        self.pending = None
        self.deadline = 0

    def snapshot(self):
        if (self.pending or self.status == "restarting") and monotonic() >= self.deadline:
            self.pending = None
            self.status = "timeout"
        return {"version": self.version, "status": self.status, "target": self.target}

    async def request(self, channel, target):
        self.snapshot()
        if self.status == "legacy":
            raise HTTPException(409, "This client needs a manual update first.")
        if self.pending or self.status == "restarting":
            raise HTTPException(409, "Client maintenance already in progress.")
        if target and (self.status != "available" or target != self.target):
            raise HTTPException(409, "Check this host for updates again.")
        if target and channel.pending:
            raise HTTPException(409, "Host busy. Retry when calls finish.")
        self.pending = secrets.token_hex(16)
        self.deadline = monotonic() + 200
        self.status = "installing" if target else "checking"
        self.target = target
        frame = {"type": "client_update", "id": self.pending, "target": target}
        try:
            async with asyncio.timeout(5), channel.sending:
                await channel.socket.send_json(frame)
        except (TimeoutError, OSError, RuntimeError) as exc:
            self.pending = None
            self.status = "disconnected"
            raise HTTPException(409, "Host disconnected. Check its version again.") from exc

    def receive(self, message):
        if not self.pending or message.get("id") != self.pending:
            return
        self.pending = None
        status = message.get("status")
        target = message.get("target")
        if isinstance(status, str) and status in ERRORS:
            self.status = status
        elif self.status == "checking" and release(target) and (
            (status == "available" and newer(target, self.version))
            or (status == "current" and release(self.version) and not newer(target, self.version))
            or (status == "development" and not release(self.version))
        ):
            self.status, self.target = status, target
        elif self.status == "installing" and status == "restarting" and target == self.target:
            self.status = status
            self.deadline = monotonic() + 45
        else:
            self.status = "invalid"
