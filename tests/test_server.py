"""MINSH settings and MCP gateway."""

import os
from tempfile import TemporaryDirectory
from unittest import IsolatedAsyncioTestCase, TestCase
from unittest.mock import patch

import httpx
from mcp import ClientSession
from mcp.client.streamable_http import streamable_http_client

from minsh_server import __version__
from minsh_server.config import Settings
from minsh_server.main import create_app
from tests.owner_support import post, setup


class SettingsTests(TestCase):
    def test_settings_are_loaded_from_environment(self) -> None:
        with patch.dict(
            os.environ,
            {
                "MINSH_HOST": "127.0.0.1",
                "MINSH_PORT": "3610",
                "MINSH_VERSION": "0.2.0",
            },
        ):
            self.assertEqual(
                Settings.from_env(),
                Settings(host="127.0.0.1", port=3610, version="0.2.0"),
            )

    def test_registration_identifiers_are_not_read_from_environment(self) -> None:
        with patch.dict(
            os.environ,
            {
                "MCP_REGISTRATION_UUID": "00000000-0000-0000-0000-000000000001",
                "MCP_REGISTRATION_CODE": "87654321",
            },
        ):
            settings = Settings.from_env()

        self.assertFalse(hasattr(settings, "registration_uuid"))
        self.assertFalse(hasattr(settings, "registration_code"))

    def test_legacy_contract_cannot_override_the_gateway(self) -> None:
        with patch.dict(os.environ, {"MINSH_CONTRACT_FILE": "/tmp/presentation.toml"}):
            settings = Settings.from_env()

        self.assertFalse(hasattr(settings, "mcp_contract_file"))

    def test_execution_timeout_is_optional_and_configurable(self) -> None:
        with patch.dict(
            os.environ,
            {"MINSH_REQUEST_EXECUTION_TIMEOUT_SECONDS": "45"},
        ):
            settings = Settings.from_env()
        self.assertEqual(settings.request_execution_timeout_seconds, 45)

        with patch.dict(
            os.environ,
            {"MINSH_REQUEST_EXECUTION_TIMEOUT_SECONDS": "null"},
        ):
            settings = Settings.from_env()
        self.assertIsNone(settings.request_execution_timeout_seconds)

    def test_upstream_keepalive_is_configurable(self) -> None:
        with patch.dict(
            os.environ,
            {"MINSH_UPSTREAM_KEEPALIVE_SECONDS": "17"},
        ):
            settings = Settings.from_env()

        self.assertEqual(settings.upstream_keepalive_seconds, 17)

    def test_upstream_keepalive_must_be_positive(self) -> None:
        with (
            patch.dict(
                os.environ,
                {"MINSH_UPSTREAM_KEEPALIVE_SECONDS": "0"},
            ),
            self.assertRaisesRegex(ValueError, "UPSTREAM_KEEPALIVE"),
        ):
            Settings.from_env()


class HttpHealthTests(IsolatedAsyncioTestCase):
    async def test_health_endpoint_returns_stable_json(self) -> None:
        path = self.enterContext(TemporaryDirectory()) + "/db"
        app = create_app(Settings(database_path=path))

        async with app.router.lifespan_context(app):
            transport = httpx.ASGITransport(app=app)
            async with httpx.AsyncClient(
                transport=transport,
                base_url="http://localhost:3600",
            ) as client:
                response = await client.get("/health")

        self.assertEqual(response.status_code, 200)
        self.assertEqual(
            response.json(),
            {"status": "ok", "service": "minsh_server"},
        )


class McpGatewayTests(IsolatedAsyncioTestCase):
    async def test_shell_is_the_only_public_tool(self) -> None:
        path = self.enterContext(TemporaryDirectory()) + "/db"
        app = create_app(Settings(database_path=path))

        async with app.router.lifespan_context(app):
            transport = httpx.ASGITransport(app=app)
            async with httpx.AsyncClient(
                transport=transport,
                base_url="http://localhost:3600",
            ) as http_client:
                await setup(http_client, path)
                raw = (await post(http_client, "create-key", label="MCP")).json()["key"]
                http_client.headers["Authorization"] = f"Bearer {raw}"
                async with (
                    streamable_http_client(
                        "http://localhost:3600/",
                        http_client=http_client,
                    ) as (read_stream, write_stream, _),
                    ClientSession(read_stream, write_stream) as session,
                ):
                    initialize_result = await session.initialize()
                    tools = await session.list_tools()
                    result = await session.call_tool(
                        "minsh", arguments={"command": "ls / --json"}
                    )
                    obsolete = await session.call_tool(
                        "minsh_devices_list", arguments={}
                    )

        self.assertTrue(obsolete.isError)
        self.assertEqual([tool.name for tool in tools.tools], ["minsh"])
        tool = tools.tools[0]
        self.assertEqual(tool.inputSchema["required"], ["command"])
        self.assertEqual(set(tool.inputSchema["properties"]), {"command"})
        self.assertFalse(tool.annotations.readOnlyHint)
        self.assertTrue(tool.annotations.destructiveHint)
        self.assertTrue(tool.annotations.openWorldHint)
        self.assertEqual(initialize_result.serverInfo.name, "MINSH")
        self.assertEqual(initialize_result.serverInfo.version, __version__)
        self.assertIn("AGENTS.md", initialize_result.instructions)
        self.assertNotIn("minsh_tool_call", initialize_result.instructions)
        self.assertFalse(result.isError)
        self.assertEqual(
            [r["path"] for r in result.structuredContent["entries"]], ["/AGENTS.md"]
        )
