"""Loopback-only TLS terminator for HTTPS and WSS integration tests."""

import asyncio
import contextlib
import ssl
import tempfile
from datetime import UTC, datetime, timedelta
from pathlib import Path

from cryptography import x509
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec
from websockets.frames import Opcode
from websockets.protocol import OPEN, SERVER, Protocol


def local_certificate(directory):
    key = ec.generate_private_key(ec.SECP256R1())
    name = x509.Name([x509.NameAttribute(x509.NameOID.COMMON_NAME, "localhost")])
    now = datetime.now(UTC)
    cert = (
        x509.CertificateBuilder()
        .subject_name(name)
        .issuer_name(name)
        .public_key(key.public_key())
        .serial_number(x509.random_serial_number())
        .not_valid_before(now - timedelta(minutes=1))
        .not_valid_after(now + timedelta(minutes=30))
        .add_extension(
            x509.SubjectAlternativeName([x509.DNSName("localhost")]), critical=False
        )
        .sign(key, hashes.SHA256())
    )
    pem = directory / "localhost.pem"
    pem.write_bytes(cert.public_bytes(serialization.Encoding.PEM))
    server = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    server.minimum_version = ssl.TLSVersion.TLSv1_2
    with tempfile.NamedTemporaryFile(dir=directory) as secret:
        secret.write(
            key.private_bytes(
                serialization.Encoding.PEM,
                serialization.PrivateFormat.PKCS8,
                serialization.NoEncryption(),
            )
        )
        secret.flush()
        server.load_cert_chain(pem, secret.name)
    return pem, server


async def forward(reader, writer, observe=None):
    while chunk := await reader.read(65536):
        if observe:
            observe(chunk)
        writer.write(chunk)
        await writer.drain()


class LoopbackTLS:
    def __init__(self, directory: Path, backend: int):
        self.pem, self.context = local_certificate(directory)
        self.client_context = ssl.create_default_context(cafile=self.pem)
        self.backend = backend
        self.tunnels = set()
        self.requests = set()
        self.projected = 0
        self.unfiltered = 0
        self.accept = asyncio.Event()
        self.accept.set()

    async def __aenter__(self):
        self.server = await asyncio.start_server(
            self.handle, "127.0.0.1", 0, ssl=self.context
        )
        self.url = "https://localhost:" + str(self.server.sockets[0].getsockname()[1])
        return self

    async def __aexit__(self, *_):
        self.server.close()
        for request in self.requests:
            request.cancel()
        await asyncio.gather(*self.requests, return_exceptions=True)
        await self.server.wait_closed()

    def observe_tunnel(self):
        # Decode a copy of the test client's masked frames. Keep only counts.
        protocol = Protocol(SERVER, state=OPEN, max_size=16 << 20)

        def observe(chunk):
            protocol.receive_data(chunk)
            for frame in protocol.events_received():
                if frame.opcode == Opcode.TEXT:
                    self.projected += b"FixtureSubject" in frame.data
                    self.unfiltered += b"FixtureBody" in frame.data
            protocol.data_to_send()

        return observe

    async def handle(self, reader, writer):
        request = asyncio.current_task()
        self.requests.add(request)
        peers = [writer]
        tasks = []
        try:
            # Only inspect the method and path prefix. Do not retain headers.
            start = await reader.readline()
            tunnel = start.startswith(b"GET /v1/tunnels/")
            if tunnel:
                await self.accept.wait()
                self.tunnels.add(writer)
            upstream, out = await asyncio.open_connection("127.0.0.1", self.backend)
            peers.append(out)
            out.write(start)
            observer = None
            if tunnel:
                out.write(await reader.readuntil(b"\r\n\r\n"))
                observer = self.observe_tunnel()
            tasks = [
                asyncio.create_task(forward(reader, out, observer)),
                asyncio.create_task(forward(upstream, writer)),
            ]
            await asyncio.wait(tasks, return_when=asyncio.FIRST_COMPLETED)
        except OSError, asyncio.IncompleteReadError:
            # The proxy can be ready slightly before the origin.
            pass
        finally:
            self.tunnels.discard(writer)
            self.requests.discard(request)
            for task in tasks:
                task.cancel()
            for peer in peers:
                peer.close()
            await asyncio.gather(*tasks, return_exceptions=True)

    @contextlib.contextmanager
    def outage(self):
        assert self.tunnels
        self.accept.clear()
        for writer in self.tunnels:
            writer.close()
        try:
            yield
        finally:
            self.accept.set()
