"""Host credentials and discovery through the single MINSH tool."""

from contextlib import asynccontextmanager
from tempfile import TemporaryDirectory
from unittest import IsolatedAsyncioTestCase

import httpx
from mcp import ClientSession
from mcp.client.streamable_http import streamable_http_client

from minsh_server.config import Settings
from minsh_server.device_crypto import canonical_enrollment_transcript, encode_bytes
from minsh_server.main import create_app
from minsh_server.models import DeviceMetadata
from minsh_server.storage import ApiKeyStore, DeviceStore
from tests.enrollment_support import new_key
from tests.owner_support import approve, post, setup


class TransportTests(IsolatedAsyncioTestCase):
    @asynccontextmanager
    async def _client(self, directory: str):
        app = create_app(
            Settings(
                database_path=f"{directory}/mux.db",
                request_timeout_seconds=2,
            ),
        )
        async with (
            app.router.lifespan_context(app),
            httpx.AsyncClient(
                transport=httpx.ASGITransport(app=app),
                base_url="http://localhost:3600",
                follow_redirects=False,
            ) as client,
        ):
            path = f"{directory}/mux.db"
            await setup(client, path)
            yield client, ApiKeyStore(path)

    async def _mcp_token(self, client: httpx.AsyncClient) -> str:
        return (await post(client, "create-key", label="Test")).json()["key"]

    async def _enroll_and_authorize(
        self, client: httpx.AsyncClient
    ) -> tuple[dict, str]:
        private_key, public_key, key_id = new_key()
        initial = (
            await client.post(
                "/v1/device-enrollments",
                json={"mode": "NEW", "public_key": public_key, "key_id": key_id},
            )
        ).json()
        transcript = canonical_enrollment_transcript(
            enrollment_id=initial["enrollment_id"],
            challenge=initial["challenge"],
            mode="NEW",
            key_id=initial["key_id"],
            audience="http://localhost:3600",
        )
        enrollment = (
            await client.post(
                "/v1/device-enrollments/proof",
                json={
                    "device_code": initial["device_code"],
                    "signature": encode_bytes(private_key.sign(transcript)),
                },
            )
        ).json()
        await approve(client, enrollment["user_code"])
        token = await client.post(
            "/v1/device-enrollments/token",
            json={"device_code": enrollment["device_code"], "wait_seconds": 0},
        )
        self.assertEqual(token.status_code, 200)
        enrollment.update(
            connector_id=token.json()["connector_id"],
            tunnel_id=token.json()["tunnel_id"],
        )
        return enrollment, token.json()["access_token"]

    async def test_metadata_auth_and_retired_poll(self) -> None:
        with TemporaryDirectory() as directory:
            async with self._client(directory) as (client, _):
                enrollment, token = await self._enroll_and_authorize(client)
                metadata = await client.get(
                    f"/v1/tunnels/{enrollment['tunnel_id']}",
                    headers={"Authorization": f"Bearer {token}"},
                )
                wrong = await client.get(
                    f"/v1/tunnels/{enrollment['tunnel_id']}",
                    headers={"Authorization": "Bearer wrong-token"},
                )
                empty_poll = await client.get(
                    f"/v1/tunnels/{enrollment['tunnel_id']}/poll",
                    headers={"Authorization": f"Bearer {token}"},
                )

        self.assertEqual(metadata.status_code, 200)
        self.assertEqual(metadata.json()["id"], enrollment["tunnel_id"])
        self.assertEqual(metadata.json()["connector_id"], enrollment["connector_id"])
        self.assertEqual(wrong.status_code, 401)
        self.assertEqual(empty_poll.status_code, 404)

    async def test_host_discovery_is_user_scoped(self) -> None:
        with TemporaryDirectory() as directory:
            async with self._client(directory) as (client, key_store):
                enrollment, token = await self._enroll_and_authorize(client)
                store = DeviceStore(f"{directory}/mux.db")
                view = await store.authenticate_tunnel(enrollment["tunnel_id"], token)
                self.assertTrue(
                    await store.mark_tunnel_online(
                        view.id,
                        credential_generation=view.credential_generation,
                        metadata=DeviceMetadata(
                            name="DevHost", description="Home development host."
                        ),
                    )
                )
                await store.mark_tunnel_offline(
                    view.id, credential_generation=view.credential_generation
                )
                await key_store.assign_alias(enrollment["connector_id"], "DevHost")
                key = (
                    await post(
                        client,
                        "create-key",
                        label="Demo",
                        hosts=[enrollment["connector_id"]],
                    )
                ).json()["key"]
                client.headers["Authorization"] = f"Bearer {key}"
                async with (
                    streamable_http_client(
                        "http://localhost:3600/mcp",
                        http_client=client,
                    ) as (read_stream, write_stream, _),
                    ClientSession(read_stream, write_stream) as session,
                ):
                    await session.initialize()
                    discovered = await session.call_tool(
                        "minsh", arguments={"command": "ls / --json"}
                    )
                _, foreign_key = await key_store.create("other-principal", "Other")
                client.headers["Authorization"] = f"Bearer {foreign_key}"
                async with (
                    streamable_http_client(
                        "http://localhost:3600/mcp",
                        http_client=client,
                    ) as (read_stream, write_stream, _),
                    ClientSession(read_stream, write_stream) as session,
                ):
                    await session.initialize()
                    foreign = await session.call_tool(
                        "minsh", arguments={"command": "ls / --json"}
                    )

        hosts = [
            item
            for item in discovered.structuredContent["entries"]
            if item["type"] == "host"
        ]
        self.assertEqual(len(hosts), 1)
        self.assertEqual(hosts[0]["name"], "DevHost.host")
        self.assertEqual(hosts[0]["description"], "Home development host.")
        self.assertFalse(hosts[0]["online"])
        self.assertEqual(
            [item["name"] for item in foreign.structuredContent["entries"]],
            ["AGENTS.md"],
        )

    async def test_legacy_minsh_execution_surface_is_not_public(self) -> None:
        with TemporaryDirectory() as directory:
            async with self._client(directory) as (client, _):
                client.headers["Authorization"] = (
                    f"Bearer {await self._mcp_token(client)}"
                )
                async with (
                    streamable_http_client(
                        "http://localhost:3600/mcp",
                        http_client=client,
                    ) as (read_stream, write_stream, _),
                    ClientSession(read_stream, write_stream) as session,
                ):
                    await session.initialize()
                    tools = await session.list_tools()

        names = {tool.name for tool in tools.tools}
        self.assertEqual(names, {"minsh"})
        self.assertNotIn("minsh_call", names)
        self.assertNotIn("minsh_describe", names)
        self.assertNotIn("minsh_describe_tool", names)
