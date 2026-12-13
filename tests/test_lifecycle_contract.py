"""Regression tests for the server lifecycle and enrollment contracts."""

import asyncio
import os
import sqlite3
from contextlib import asynccontextmanager
from tempfile import TemporaryDirectory
from unittest import IsolatedAsyncioTestCase
from unittest.mock import patch

import httpx

from minsh_server.config import Settings
from minsh_server.main import create_app, main, provision
from minsh_server.storage import DeviceStore, ServerRealmChanged
from tests.enrollment_support import create_new_enrollment, new_key



class RealmContractTests(IsolatedAsyncioTestCase):
    async def test_realm_is_stable_for_restart_and_device_reset(self) -> None:
        with TemporaryDirectory() as directory:
            store = DeviceStore(f"{directory}/mux.db")
            await store.initialize()
            first_realm = await store.get_realm_id()
            enrollment, _ = await create_new_enrollment(store)
            self.assertIsNotNone(await store.authorize_user_code(enrollment.user_code, "user-a"))
            self.assertIsNotNone(await store.issue_access_token(enrollment.device_code))

            restarted = DeviceStore(f"{directory}/mux.db")
            await restarted.initialize()
            self.assertEqual(await restarted.get_realm_id(), first_realm)
            await restarted.reset()
            self.assertEqual(await restarted.get_realm_id(), first_realm)

    async def test_existing_database_gets_realm_without_losing_devices(self) -> None:
        with TemporaryDirectory() as directory:
            path = f"{directory}/mux.db"
            store = DeviceStore(path)
            await store.initialize()
            enrollment, _ = await create_new_enrollment(store)
            self.assertIsNotNone(await store.authorize_user_code(enrollment.user_code, "user-a"))
            self.assertIsNotNone(await store.issue_access_token(enrollment.device_code))
            with sqlite3.connect(path) as connection:
                connection.execute("DROP TABLE minsh_metadata")

            migrated = DeviceStore(path)
            await migrated.initialize()
            self.assertRegex(await migrated.get_realm_id(), r"^[0-9a-f-]{36}$")
            with sqlite3.connect(path) as connection:
                self.assertEqual(connection.execute("SELECT COUNT(*) FROM connectors").fetchone()[0], 1)

    async def test_cli_reset_devices_preserves_realm_and_init_rotates_it(self) -> None:
        with TemporaryDirectory() as directory:
            path = f"{directory}/mux.db"
            store = DeviceStore(path)
            await store.initialize()
            first_realm = await store.get_realm_id()
            with patch.dict(os.environ, {"MINSH_DB": path}, clear=False):
                with patch("uvicorn.run"):
                    await asyncio.to_thread(main, ["--reset-devices"])
            self.assertEqual(await DeviceStore(path).get_realm_id(), first_realm)
            with patch.dict(os.environ, {"MINSH_DB": path}, clear=False):
                with patch("uvicorn.run"):
                    await provision(Settings(database_path=path), wipe=True)
            self.assertNotEqual(await DeviceStore(path).get_realm_id(), first_realm)

    async def test_realm_mismatch_is_checked_before_reauth_row_creation(self) -> None:
        with TemporaryDirectory() as directory:
            store = DeviceStore(f"{directory}/mux.db")
            await store.initialize()
            enrollment, _ = await create_new_enrollment(store)
            await store.authorize_user_code(enrollment.user_code, "user-a")
            issued = await store.issue_access_token(enrollment.device_code)
            assert issued is not None
            view, _ = issued
            matching = await store.create_enrollment(
                mode="REAUTH",
                target_connector_id=view.connector_id,
                key_id=enrollment.key_id,
                expected_realm_id=await store.get_realm_id(),
            )
            self.assertEqual(matching.realm_id, await store.get_realm_id())
            await store.reset()
            with self.assertRaises(ServerRealmChanged):
                await store.create_enrollment(
                    mode="REAUTH",
                    target_connector_id=view.connector_id,
                    key_id=enrollment.key_id,
                    expected_realm_id="00000000-0000-0000-0000-000000000000",
                )
            with sqlite3.connect(store.database_path) as connection:
                self.assertEqual(connection.execute("SELECT COUNT(*) FROM enrollments").fetchone()[0], 0)


class EnrollmentErrorContractTests(IsolatedAsyncioTestCase):
    @asynccontextmanager
    async def _client(self, directory: str):
        app = create_app(
            Settings(database_path=f"{directory}/mux.db"),
        )
        async with app.router.lifespan_context(app):
            async with httpx.AsyncClient(
                transport=httpx.ASGITransport(app=app),
                base_url="http://localhost:3600",
            ) as client:
                yield client

    async def test_validation_and_reauth_failures_use_stable_envelopes(self) -> None:
        with TemporaryDirectory() as directory:
            async with self._client(directory) as client:
                invalid = await client.post("/v1/device-enrollments", json={})
                invalid_proof = await client.post(
                    "/v1/device-enrollments/proof",
                    json={"device_code": "x" * 32, "signature": "x" * 86},
                )
                invalid_token = await client.post(
                    "/v1/device-enrollments/token",
                    json={"device_code": "x" * 32, "wait_seconds": 0},
                )
                _, _, key_id = new_key()
                reauth = await client.post(
                    "/v1/device-enrollments",
                    json={
                        "mode": "REAUTH",
                        "connector_id": "missing-connector",
                        "key_id": key_id,
                    },
                )

        self.assertEqual(invalid.status_code, 422)
        self.assertEqual(invalid.json()["error"]["code"], "INVALID_REQUEST")
        self.assertNotIn("detail", invalid.json())
        self.assertEqual(invalid_proof.status_code, 400)
        self.assertEqual(invalid_proof.json()["error"]["code"], "ENROLLMENT_PROOF_INVALID")
        self.assertEqual(invalid_token.status_code, 400)
        self.assertEqual(invalid_token.json()["error"]["code"], "ENROLLMENT_INVALID")
        self.assertEqual(reauth.status_code, 400)
        self.assertEqual(reauth.json()["error"]["code"], "DEVICE_REAUTH_FAILED")
