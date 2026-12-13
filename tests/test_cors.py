"""CORS interoperability tests for the MCP HTTP transport."""

from tempfile import TemporaryDirectory
from unittest import IsolatedAsyncioTestCase

import httpx

from minsh_server.config import Settings
from minsh_server.main import create_app
from minsh_server.storage import ApiKeyStore


ALLOWED_ORIGIN = "http://192.168.17.18:8000"


class CorsTransportTests(IsolatedAsyncioTestCase):
    async def asyncSetUp(self) -> None:
        self.directory = TemporaryDirectory()
        self.database_path = f"{self.directory.name}/mux.db"
        self.key_store = ApiKeyStore(self.database_path)
        await self.key_store.initialize()
        _, self.valid_key = await self.key_store.create("test-principal", "CORS test")
        self.app = create_app(
            Settings(
                database_path=self.database_path,
            ),
            minsh_auth_key_store=self.key_store,
        )
        self.client = httpx.AsyncClient(
            transport=httpx.ASGITransport(app=self.app),
            base_url="http://127.0.0.1",
        )

    async def asyncTearDown(self) -> None:
        await self.client.aclose()
        self.directory.cleanup()

    async def test_allowed_preflight_does_not_require_bearer_auth(self) -> None:
        response = await self.client.options(
            "/",
            headers={
                "Origin": ALLOWED_ORIGIN,
                "Access-Control-Request-Method": "POST",
                "Access-Control-Request-Headers": "authorization,content-type",
            },
        )

        self.assertIn(response.status_code, (200, 204))
        self.assertEqual(response.headers["access-control-allow-origin"], "*")
        self.assertIn("POST", response.headers["access-control-allow-methods"])
        allowed_headers = response.headers["access-control-allow-headers"].lower()
        self.assertIn("authorization", allowed_headers)
        self.assertIn("content-type", allowed_headers)

    async def test_arbitrary_origin_is_granted_cors_permission(self) -> None:
        response = await self.client.options(
            "/",
            headers={
                "Origin": "http://localhost:5173",
                "Access-Control-Request-Method": "POST",
                "Access-Control-Request-Headers": "authorization,content-type",
            },
        )

        self.assertIn(response.status_code, (200, 204))
        self.assertEqual(response.headers["access-control-allow-origin"], "*")

    async def test_initialize_exposes_mcp_session_header(self) -> None:
        async with self.app.router.lifespan_context(self.app):
            response = await self.client.post(
                "/",
                headers={
                    "Origin": ALLOWED_ORIGIN,
                    "Authorization": f"Bearer {self.valid_key}",
                    "Accept": "application/json, text/event-stream",
                    "Content-Type": "application/json",
                    "MCP-Protocol-Version": "2025-06-18",
                },
                json={
                    "jsonrpc": "2.0",
                    "id": 1,
                    "method": "initialize",
                    "params": {
                        "protocolVersion": "2025-06-18",
                        "capabilities": {},
                        "clientInfo": {"name": "cors-test", "version": "1.0"},
                    },
                },
            )

        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.headers["access-control-allow-origin"], "*")
        self.assertNotIn("access-control-allow-credentials", response.headers)
        # The current MINSH server is stateless, so it does not emit a session
        # identifier; the exposure remains configured for stateful MCP peers.
        self.assertIn("mcp-session-id", response.headers["access-control-expose-headers"].lower())

    async def test_mcp_authentication_is_unchanged(self) -> None:
        request = {
            "jsonrpc": "2.0",
            "id": 1,
            "method": "initialize",
            "params": {
                "protocolVersion": "2025-06-18",
                "capabilities": {},
                "clientInfo": {"name": "cors-test", "version": "1.0"},
            },
        }
        common = {
            "Origin": ALLOWED_ORIGIN,
            "Accept": "application/json, text/event-stream",
            "Content-Type": "application/json",
        }

        async with self.app.router.lifespan_context(self.app):
            no_auth = await self.client.post("/", headers=common, json=request)
            invalid = await self.client.post(
                "/", headers={**common, "Authorization": "Bearer minshk_invalid"}, json=request
            )
            valid = await self.client.post(
                "/",
                headers={**common, "Authorization": f"Bearer {self.valid_key}"},
                json=request,
            )
            other_origin = await self.client.post(
                "/",
                headers={**common, "Origin": "http://10.20.30.40:39127", "Authorization": f"Bearer {self.valid_key}"},
                json=request,
            )
            no_origin = await self.client.post("/", json=request)

        self.assertEqual(no_auth.status_code, 401)
        self.assertEqual(invalid.status_code, 401)
        self.assertEqual(valid.status_code, 200)
        self.assertEqual(other_origin.status_code, 200)
        self.assertEqual(no_origin.status_code, 401)
        self.assertNotIn("access-control-allow-origin", no_origin.headers)

    async def test_account_routes_do_not_receive_mcp_cors(self) -> None:
        async with self.app.router.lifespan_context(self.app):
            response = await self.client.get(
                "/account/api-keys",
                headers={"Origin": "http://localhost:5173"},
            )

        self.assertNotIn("access-control-allow-origin", response.headers)
