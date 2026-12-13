"""Enrollment challenge, browser authorization, and credential lifecycle tests."""

from contextlib import asynccontextmanager
import asyncio
from datetime import datetime, timedelta, timezone
import sqlite3
from tempfile import TemporaryDirectory
from unittest import IsolatedAsyncioTestCase

import httpx

from tests.owner_support import approve, setup
from minsh_server.config import Settings
from minsh_server.device_crypto import canonical_enrollment_transcript, encode_bytes
from minsh_server.main import create_app
from tests.enrollment_support import new_key



class EnrollmentTests(IsolatedAsyncioTestCase):
    @asynccontextmanager
    async def _client(self, directory: str):
        app = create_app(
            Settings(database_path=f"{directory}/mux.db"),
        )
        async with app.router.lifespan_context(app):
            async with httpx.AsyncClient(
                transport=httpx.ASGITransport(app=app),
                base_url="http://localhost:3600",
                follow_redirects=False,
            ) as client:
                await setup(client, f"{directory}/mux.db")
                yield client

    async def _create_and_prove(self, client: httpx.AsyncClient) -> tuple[dict, object]:
        private_key, public_key, key_id = new_key()
        response = await client.post(
            "/v1/device-enrollments",
            json={"mode": "NEW", "public_key": public_key, "key_id": key_id},
        )
        self.assertEqual(response.status_code, 200)
        initial = response.json()
        self.assertRegex(initial["realm_id"], r"^[0-9a-f-]{36}$")
        transcript = canonical_enrollment_transcript(
            enrollment_id=initial["enrollment_id"],
            challenge=initial["challenge"],
            mode="NEW",
            key_id=initial["key_id"],
            audience="http://localhost:3600",
        )
        proof = await client.post(
            "/v1/device-enrollments/proof",
            json={
                "device_code": initial["device_code"],
                "signature": encode_bytes(private_key.sign(transcript)),
            },
        )
        self.assertEqual(proof.status_code, 200)
        self.assertEqual(proof.json()["realm_id"], initial["realm_id"])
        return proof.json(), private_key

    async def _authorize_browser(self, client: httpx.AsyncClient, user_code: str) -> None:
        await approve(client, user_code)

    async def test_anonymous_enrollment_is_ephemeral_until_proof_and_auth(self) -> None:
        with TemporaryDirectory() as directory:
            async with self._client(directory) as client:
                private_key, public_key, key_id = new_key()
                response = await client.post(
                    "/v1/device-enrollments",
                    json={"mode": "NEW", "public_key": public_key, "key_id": key_id},
                )
                body = response.json()
            with sqlite3.connect(f"{directory}/mux.db") as connection:
                counts = [connection.execute(f"SELECT COUNT(*) FROM {name}").fetchone()[0] for name in ("connectors", "tunnels", "enrollments")]
        self.assertEqual(response.status_code, 200)
        self.assertIsNone(body["connector_id"])
        self.assertIsNone(body["tunnel_id"])
        self.assertIsNone(body["user_code"])
        self.assertEqual(counts, [0, 0, 1])
        self.assertIsNotNone(private_key)

    async def test_proof_and_browser_authorization_create_device_on_final_exchange(self) -> None:
        with TemporaryDirectory() as directory:
            async with self._client(directory) as client:
                enrollment, _ = await self._create_and_prove(client)
                await self._authorize_browser(client, enrollment["user_code"])
                token = await client.post(
                    "/v1/device-enrollments/token",
                    json={"device_code": enrollment["device_code"], "wait_seconds": 0},
                )
        self.assertEqual(token.status_code, 200)
        self.assertEqual(token.json()["realm_id"], enrollment["realm_id"])
        self.assertRegex(token.json()["connector_id"], r"^[0-9a-f-]{36}$")
        self.assertNotEqual(token.json()["connector_id"], token.json()["tunnel_id"])

    async def test_pending_token_exchange_wakes_after_browser_authorization(self) -> None:
        with TemporaryDirectory() as directory:
            async with self._client(directory) as client:
                enrollment, _ = await self._create_and_prove(client)
                waiter = asyncio.create_task(client.post(
                    "/v1/device-enrollments/token",
                    json={"device_code": enrollment["device_code"], "wait_seconds": 25},
                ))
                await asyncio.sleep(0)
                await self._authorize_browser(client, enrollment["user_code"])
                response = await asyncio.wait_for(waiter, timeout=2)
        self.assertEqual(response.status_code, 200)

    async def test_pending_exchange_returns_202_and_device_code_is_single_use(self) -> None:
        with TemporaryDirectory() as directory:
            async with self._client(directory) as client:
                enrollment, _ = await self._create_and_prove(client)
                pending = await client.post(
                    "/v1/device-enrollments/token",
                    json={"device_code": enrollment["device_code"], "wait_seconds": 0},
                )
                await self._authorize_browser(client, enrollment["user_code"])
                first = await client.post(
                    "/v1/device-enrollments/token",
                    json={"device_code": enrollment["device_code"], "wait_seconds": 0},
                )
                replay = await client.post(
                    "/v1/device-enrollments/token",
                    json={"device_code": enrollment["device_code"], "wait_seconds": 0},
                )
        self.assertEqual(pending.status_code, 202)
        self.assertEqual(pending.json()["realm_id"], enrollment["realm_id"])
        self.assertEqual(first.status_code, 200)
        self.assertEqual(replay.status_code, 400)

    async def test_reauth_reuses_ids_and_rotates_token(self) -> None:
        with TemporaryDirectory() as directory:
            async with self._client(directory) as client:
                first, private_key = await self._create_and_prove(client)
                await self._authorize_browser(client, first["user_code"])
                first_token = (await client.post(
                    "/v1/device-enrollments/token",
                    json={"device_code": first["device_code"], "wait_seconds": 0},
                )).json()
                reauth = await client.post(
                    "/v1/device-enrollments",
                    json={
                        "mode": "REAUTH",
                        "connector_id": first_token["connector_id"],
                        "key_id": first["key_id"],
                    },
                )
                body = reauth.json()
                self.assertEqual(body["realm_id"], first["realm_id"])
                transcript = canonical_enrollment_transcript(
                    enrollment_id=body["enrollment_id"],
                    challenge=body["challenge"],
                    mode="REAUTH",
                    key_id=body["key_id"],
                    connector_id=first_token["connector_id"],
                    audience="http://localhost:3600",
                )
                proof = await client.post(
                    "/v1/device-enrollments/proof",
                    json={"device_code": body["device_code"], "signature": encode_bytes(private_key.sign(transcript))},
                )
                await self._authorize_browser(client, proof.json()["user_code"])
                second = await client.post(
                    "/v1/device-enrollments/token",
                    json={"device_code": body["device_code"], "wait_seconds": 0},
                )
                old = await client.get(
                    f"/v1/tunnels/{first_token['tunnel_id']}",
                    headers={"Authorization": f"Bearer {first_token['access_token']}"},
                )
        self.assertEqual(proof.status_code, 200)
        self.assertEqual(second.status_code, 200)
        self.assertEqual(second.json()["realm_id"], first["realm_id"])
        self.assertEqual(second.json()["connector_id"], first_token["connector_id"])
        self.assertEqual(second.json()["tunnel_id"], first_token["tunnel_id"])
        self.assertEqual(old.status_code, 401)

    async def test_expired_enrollment_is_deleted_and_cannot_exchange(self) -> None:
        with TemporaryDirectory() as directory:
            database_path = f"{directory}/mux.db"
            async with self._client(directory) as client:
                enrollment, _ = await self._create_and_prove(client)
                with sqlite3.connect(database_path) as connection:
                    connection.execute(
                        "UPDATE enrollments SET expires_at = ? WHERE enrollment_id = ?",
                        ((datetime.now(timezone.utc) - timedelta(seconds=1)).isoformat(), enrollment["enrollment_id"]),
                    )
                response = await client.post(
                    "/v1/device-enrollments/token",
                    json={"device_code": enrollment["device_code"], "wait_seconds": 0},
                )
                with sqlite3.connect(database_path) as connection:
                    count = connection.execute("SELECT COUNT(*) FROM enrollments").fetchone()[0]
        self.assertEqual(response.status_code, 400)
        self.assertEqual(count, 0)

    async def test_secrets_are_not_stored_in_plaintext(self) -> None:
        with TemporaryDirectory() as directory:
            database_path = f"{directory}/mux.db"
            async with self._client(directory) as client:
                enrollment, _ = await self._create_and_prove(client)
                await self._authorize_browser(client, enrollment["user_code"])
                token = (await client.post(
                    "/v1/device-enrollments/token",
                    json={"device_code": enrollment["device_code"], "wait_seconds": 0},
                )).json()["access_token"]
            with sqlite3.connect(database_path) as connection:
                dump = "\n".join(connection.iterdump())
        self.assertNotIn(enrollment["device_code"], dump)
        self.assertNotIn(enrollment["user_code"].replace("-", ""), dump)
        self.assertNotIn(token, dump)
