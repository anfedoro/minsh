"""In-memory authorization waiters for single-process enrollment."""

import asyncio


class AuthorizationWaiter:
    """Wake token exchanges as soon as browser authorization commits."""

    def __init__(self) -> None:
        self._events: dict[str, asyncio.Event] = {}
        self._lock = asyncio.Lock()

    async def prepare(self, enrollment_id: str) -> None:
        """Register a waiter before rechecking state to close the wake-up race."""
        async with self._lock:
            self._events.setdefault(enrollment_id, asyncio.Event())

    async def wait(self, enrollment_id: str, timeout_seconds: float) -> None:
        """Wait for one enrollment or return after the bounded timeout."""
        async with self._lock:
            event = self._events.setdefault(enrollment_id, asyncio.Event())
        try:
            await asyncio.wait_for(event.wait(), timeout=timeout_seconds)
        except asyncio.TimeoutError:
            return
        finally:
            async with self._lock:
                self._events.pop(enrollment_id, None)

    async def notify(self, enrollment_id: str) -> None:
        """Wake all current waiters for one enrollment."""
        async with self._lock:
            event = self._events.get(enrollment_id)
            if event is not None:
                event.set()
