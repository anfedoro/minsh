"""Isolated v3 channel and grant fixtures."""

import asyncio


class Socket:
    def __init__(self):
        self.sent = asyncio.Queue()
        self.incoming = asyncio.Queue()

    async def send_json(self, message):
        self.sent.put_nowait(message)

    async def receive_json(self):
        return await self.incoming.get()

    async def receive(self):
        return await asyncio.wait_for(self.sent.get(), 2)


class Grants:
    active = True

    def __init__(self):
        self.counts = []

    async def routes(self, principal):
        return (
            {
                "dev.host": {
                    "tunnel_id": "link",
                    "device_description": "Development\n host",
                    "connector_id": "device",
                    "credential_generation": 1,
                    "grant_id": "grant",
                    "rules": None,
                }
            }
            if self.active
            else {}
        )

    async def pending_catalogs(self, connector):
        return {}

    async def assign_alias(self, connector, name):
        return "dev.host"

    async def count(self, connector, outcome):
        self.counts.append((connector, outcome))
