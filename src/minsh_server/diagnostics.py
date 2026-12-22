"""Short-lived owner diagnostics, isolated from the durable event journal."""

import asyncio
from collections import OrderedDict
from dataclasses import dataclass
from time import monotonic

CAPTURE_SECONDS = 15 * 60
RETENTION_SECONDS = 60 * 60
FIELD_BYTES = 64 * 1024
BUFFER_BYTES = 8 * 1024 * 1024
MAX_DETAILS = 256


@dataclass(frozen=True)
class Scope:
    owner: str
    key: str
    host: str
    grant: str


@dataclass
class Detail:
    scope: Scope
    expires: float
    command: bytes
    response: bytes
    truncated: bool

    @property
    def size(self):
        return len(self.command) + len(self.response)


class Diagnostics:
    """Single event loop. Replacing a grant invalidates both recording and reads."""

    def __init__(self):
        self.modes = {}
        self.details = OrderedDict()
        self.size = 0
        self.timer = None

    def _remove(self, request_id):
        self.size -= self.details.pop(request_id).size

    def _expire(self):
        now = monotonic()
        for scope, (_, start) in list(self.modes.items()):
            if start + CAPTURE_SECONDS <= now:
                del self.modes[scope]
        while self.details:
            first = next(iter(self.details))
            if self.details[first].expires > now:
                break
            self._remove(first)
        self._schedule()

    def _schedule(self):
        if self.timer:
            self.timer.cancel()
        deadlines = [start + CAPTURE_SECONDS for _, start in self.modes.values()]
        if self.details:
            deadlines.append(next(iter(self.details.values())).expires)
        self.timer = (asyncio.get_running_loop().call_later(
            max(0, min(deadlines) - monotonic()), self._expire) if deadlines else None)

    def close(self):
        if self.timer:
            self.timer.cancel()
        self.timer = None
        self.details.clear()
        self.modes.clear()
        self.size = 0

    def configure(self, scope, mode):
        self.modes.pop(scope, None)
        if mode == "clear":
            for request_id, entry in list(self.details.items()):
                if entry.scope == scope:
                    self._remove(request_id)
        elif mode in ("errors", "debug"):
            self.modes[scope] = (mode, monotonic())
        self._schedule()

    def status(self, scope):
        now = monotonic()
        mode, start = self.modes.get(scope, ("standard", now - CAPTURE_SECONDS))
        left = max(0, start + CAPTURE_SECONDS - now)
        return {"mode": mode if left else "standard", "remaining": left,
                "count": sum(d.scope == scope and d.expires > now for d in self.details.values())}

    def record(self, scope, started, event, command, result):
        setting = self.modes.get(scope)
        if not setting:
            return
        mode, start = setting
        # Neither enabling nor switching modes can capture a call already in flight.
        if started < start or monotonic() >= start + CAPTURE_SECONDS:
            return
        if mode == "errors" and event["outcome"] != "error":
            return
        raw = command.encode()
        reply = result.model_dump_json(by_alias=True, exclude_none=True).encode() if result else b""
        entry = Detail(scope, monotonic() + RETENTION_SECONDS, raw[:FIELD_BYTES], reply[:FIELD_BYTES],
                       len(raw) > FIELD_BYTES or len(reply) > FIELD_BYTES)
        self.details[event["id"]] = entry
        self.size += entry.size
        while len(self.details) > MAX_DETAILS or self.size > BUFFER_BYTES:
            self._remove(next(iter(self.details)))
        self._schedule()
        event["capture"] = mode

    def read(self, scope, request_id):
        entry = self.details.get(request_id)
        if not entry or entry.scope != scope or entry.expires <= monotonic():
            return None
        return {"command": entry.command.decode(errors="ignore"),
                "response": entry.response.decode(errors="ignore"),
                "truncated": entry.truncated, "remaining": entry.expires - monotonic()}
