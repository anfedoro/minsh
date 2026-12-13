"""Local owner and device authorization contract."""

from tempfile import TemporaryDirectory
from unittest import IsolatedAsyncioTestCase
from minsh_server.storage import ApiKeyStore


class KeyTests(IsolatedAsyncioTestCase):
    async def test_minsh_auth_key_is_digest_only_principal_scoped_and_revocable(self) -> None:
        with TemporaryDirectory() as directory:
            store = ApiKeyStore(f"{directory}/mux.db")
            await store.initialize()
            metadata, raw = await store.create("owner", "Local MCP Test")
            self.assertTrue(raw.startswith("minshk_"))
            self.assertEqual((await store.authenticate(raw)).id, "owner")
            self.assertIsNone(await store.authenticate("minshk_invalid_secret"))
            listed = await store.list_for_principal("owner")
            self.assertEqual(listed[0].key_id, metadata.key_id)
            self.assertNotIn(raw, listed[0].model_dump_json())
            self.assertTrue(await store.revoke("owner", metadata.key_id))
            self.assertIsNone(await store.authenticate(raw))
