"""Device lifecycle, reset, and quota regression tests."""

import asyncio
from contextlib import redirect_stdout
from io import StringIO
import os
import sqlite3
from tempfile import TemporaryDirectory
from unittest import TestCase
from unittest.mock import patch

from minsh_server.main import main
from minsh_server.models import DeviceMetadata, EnrollmentMode
from minsh_server.storage import DeviceStore, ApiKeyStore
from tests.enrollment_support import create_new_enrollment, new_key


class DeviceInitializationTests(TestCase):
    def test_anonymous_enrollment_has_no_durable_device(self) -> None:
        with TemporaryDirectory() as directory:
            store = DeviceStore(f"{directory}/devices.db")
            asyncio.run(store.initialize())
            _, public_key, key_id = new_key()
            enrollment = asyncio.run(store.create_enrollment(
                mode=EnrollmentMode.NEW,
                candidate_public_key=public_key,
                key_id=key_id,
            ))
            with sqlite3.connect(store.database_path) as connection:
                counts = [
                    connection.execute(f"SELECT COUNT(*) FROM {table}").fetchone()[0]
                    for table in ("connectors", "tunnels", "enrollments", "device_keys")
                ]
                row = connection.execute(
                    "SELECT device_code_digest, user_code_digest, candidate_public_key FROM enrollments"
                ).fetchone()

        self.assertEqual(counts, [0, 0, 1, 0])
        self.assertIsNone(row[1])
        self.assertNotEqual(row[0], enrollment.device_code)
        self.assertEqual(row[2], public_key)

    def test_new_flow_creates_one_connector_tunnel_and_key_after_authorization(self) -> None:
        with TemporaryDirectory() as directory:
            store = DeviceStore(f"{directory}/devices.db")
            asyncio.run(store.initialize())
            enrollment, _ = asyncio.run(create_new_enrollment(
                store,
                device=DeviceMetadata(name="DevHost", description="Development host"),
            ))
            self.assertIsNotNone(asyncio.run(store.authorize_user_code(enrollment.user_code, "user-a")))
            issued = asyncio.run(store.issue_access_token(enrollment.device_code))
            with sqlite3.connect(store.database_path) as connection:
                counts = [
                    connection.execute(f"SELECT COUNT(*) FROM {table}").fetchone()[0]
                    for table in ("connectors", "tunnels", "enrollments", "device_keys")
                ]

        self.assertIsNotNone(issued)
        self.assertEqual(counts, [1, 1, 0, 1])

    def test_same_new_key_does_not_grow_pending_rows(self) -> None:
        with TemporaryDirectory() as directory:
            store = DeviceStore(f"{directory}/devices.db")
            asyncio.run(store.initialize())
            _, public_key, key_id = new_key()
            asyncio.run(store.create_enrollment(
                mode=EnrollmentMode.NEW,
                candidate_public_key=public_key,
                key_id=key_id,
            ))
            with self.assertRaises(RuntimeError):
                asyncio.run(store.create_enrollment(
                    mode=EnrollmentMode.NEW,
                    candidate_public_key=public_key,
                    key_id=key_id,
                ))
            with sqlite3.connect(store.database_path) as connection:
                count = connection.execute("SELECT COUNT(*) FROM enrollments").fetchone()[0]
        self.assertEqual(count, 1)

    def test_init_requires_interactive_terminal(self) -> None:
        with TemporaryDirectory() as directory:
            database_path = f"{directory}/devices.db"
            store = DeviceStore(database_path)
            asyncio.run(store.initialize())
            asyncio.run(store.reset())
            output = StringIO()
            with patch.dict(os.environ, {"MINSH_DB": database_path}):
                with patch("uvicorn.run") as run:
                    with redirect_stdout(output):
                        with self.assertRaises(SystemExit):
                            main(["--init"])
        run.assert_not_called()
        self.assertEqual(output.getvalue(), "")

    def test_reset_devices_preserves_api_keys(self) -> None:
        with TemporaryDirectory() as directory:
            database_path = f"{directory}/devices.db"
            keys = ApiKeyStore(database_path)
            asyncio.run(keys.initialize())
            _, raw = asyncio.run(keys.create("owner", "Test"))
            with patch.dict(os.environ, {"MINSH_DB": database_path}):
                with patch("uvicorn.run"):
                    main(["--reset-devices"])
            self.assertEqual(asyncio.run(keys.authenticate(raw)).id, "owner")
