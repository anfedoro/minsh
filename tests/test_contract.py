"""Production gateway contains only host routing and access control."""

import sqlite3
from contextlib import closing
from importlib.util import find_spec

import pytest

from minsh_server.config import Settings
from minsh_server.main import create_app
from minsh_server.storage import DeviceStore


@pytest.mark.parametrize(
    "module", ["broker", "contract", "facade", "jobs", "minsh", "runtime", "server"]
)
def test_retired_modules_are_not_shipped(module):
    assert find_spec(f"minsh_server.{module}") is None


@pytest.mark.asyncio
async def test_gateway_does_not_create_downstream_state(tmp_path):
    path = str(tmp_path / "server.db")
    app = create_app(Settings(database_path=path))
    async with app.router.lifespan_context(app):
        with closing(sqlite3.connect(path)) as db:
            tables = {
                row[0]
                for row in db.execute(
                    "SELECT name FROM sqlite_master WHERE type='table'"
                )
            }
        assert {
            "connectors",
            "minsh_host_grants",
            "minsh_auth_keys",
            "tunnels",
        } <= tables
        assert tables.isdisjoint({"tools", "services", "minsh_jobs"})


@pytest.mark.asyncio
async def test_upgrading_leaves_previous_catalog_and_jobs_untouched(tmp_path):
    path = str(tmp_path / "server.db")
    devices = DeviceStore(path)
    await devices.initialize()
    realm = await devices.get_realm_id()
    with closing(sqlite3.connect(path)) as db, db:
        for name in ("services", "tools", "minsh_jobs"):
            db.execute(f"CREATE TABLE {name}(sentinel TEXT)")
            db.execute(f"INSERT INTO {name} VALUES ('keep')")
    app = create_app(Settings(database_path=path))
    async with app.router.lifespan_context(app):
        assert await devices.get_realm_id() == realm
        with closing(sqlite3.connect(path)) as db:
            for name in ("services", "tools", "minsh_jobs"):
                assert db.execute(f"SELECT * FROM {name}").fetchall() == [("keep",)]
