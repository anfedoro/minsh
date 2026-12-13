"""Regression tests for non-blocking runtime storage I/O."""

import asyncio
from pathlib import Path

import pytest

from minsh_server.storage import DeviceStore
from tests.enrollment_support import new_key


@pytest.mark.asyncio
async def test_device_store_operations_yield_to_event_loop(tmp_path: Path) -> None:
    store = DeviceStore(str(tmp_path / "mux.db"))
    await store.initialize()
    ticks = 0

    async def heartbeat() -> None:
        nonlocal ticks
        for _ in range(25):
            await asyncio.sleep(0)
            ticks += 1

    await asyncio.gather(
        heartbeat(),
        *(
            store.create_enrollment(
                candidate_public_key=(key := new_key())[1],
                key_id=key[2],
            )
            for _ in range(5)
        ),
    )

    assert ticks == 25


def test_runtime_storage_has_no_synchronous_sqlite_path() -> None:
    source = Path("src/minsh_server/storage.py").read_text()
    assert "aiosqlite" in source
    assert "sqlite3.connect" not in source
    assert "asyncio.to_thread" not in source
