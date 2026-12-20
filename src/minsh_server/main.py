"""FastAPI application entry point."""

import argparse
import asyncio
import getpass
import json
import logging
import os
import sqlite3
import sys
from collections.abc import AsyncIterator
from contextlib import asynccontextmanager, closing, suppress
from dataclasses import dataclass
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

from fastapi import FastAPI, HTTPException, Request, WebSocket, WebSocketDisconnect
from fastapi.exception_handlers import request_validation_exception_handler
from fastapi.exceptions import RequestValidationError
from fastapi.responses import JSONResponse, Response
from starlette.middleware.cors import CORSMiddleware

from minsh_server import build_identity
from minsh_server.auth import AuthenticationMiddleware
from minsh_server.auth.admin import mount_admin
from minsh_server.auth.owner import OwnerError, OwnerStore
from minsh_server.config import Settings, load_environment
from minsh_server.database import database_lock, restore
from minsh_server.device_crypto import decode_bytes, key_id_for_public_key
from minsh_server.elicitation import ChatTransport
from minsh_server.events import Journal
from minsh_server.enrollment import AuthorizationWaiter
from minsh_server.lifecycle import DaemonError, get_paths, start_detached, stop
from minsh_server.limits import EnrollmentRateLimiter, RequestSizeLimit
from minsh_server.models import (
    DeviceEnrollmentRequest,
    DeviceMetadata,
    EnrollmentMode,
    EnrollmentProofRequest,
    EnrollmentResponse,
    HealthResponse,
    TokenExchangeRequest,
    TunnelTokenResponse,
)
from minsh_server.router import Router, create_gateway
from minsh_server.storage import (
    ApiKeyStore,
    DeviceQuotaExceeded,
    DeviceReauthFailed,
    DeviceStore,
    EnrollmentAlreadyPending,
    EnrollmentLimitReached,
    ServerRealmChanged,
    ServerStateInvalid,
)

LOGGER = logging.getLogger("minsh_server")
ENROLLMENT_ENDPOINTS = frozenset(
    {
        "/v1/device-enrollments",
        "/v1/device-enrollments/proof",
        "/v1/device-enrollments/token",
    }
)


def enrollment_error(code: str, status_code: int, message: str) -> JSONResponse:
    """Return the stable machine-readable enrollment error envelope."""
    return JSONResponse(
        status_code=status_code,
        content={"error": {"code": code, "message": message}},
    )


def _bearer_token(request: Request) -> str | None:
    """Extract a bearer token without logging or otherwise exposing it."""
    scheme, _, token = request.headers.get("authorization", "").partition(" ")
    if scheme.lower() != "bearer" or not token:
        return None
    return token


@dataclass(slots=True)
class _ActiveTunnelConnection:
    """In-memory authoritative WSS connection and its credential generation."""

    websocket: WebSocket
    credential_generation: int


def _is_mcp_request(request: Request) -> bool:
    """Identify the fixed MCP mount paths that require API keys."""
    path = request.url.path
    return path == "/" or path == "/mcp" or path.startswith("/mcp/")


class JsonFormatter(logging.Formatter):
    """Format application log records as JSON objects."""

    def format(self, record: logging.LogRecord) -> str:
        payload: dict[str, Any] = {
            "event": getattr(record, "event", record.getMessage()),
            "message": record.getMessage(),
        }
        for field in (
            "host", "port", "version", "path", "principal", "tool",
            "request_id", "category", "duration_ms",
        ):
            value = getattr(record, field, None)
            if value is not None:
                payload[field] = value
        return json.dumps(payload, sort_keys=True)


def configure_logging() -> None:
    """Configure JSON logging for the application process."""
    handler = logging.StreamHandler()
    handler.setFormatter(JsonFormatter())
    logging.basicConfig(level=logging.INFO, handlers=[handler], force=True)


def create_app(
    settings: Settings | None = None,
    device_store: DeviceStore | None = None,
    minsh_auth_key_store: ApiKeyStore | None = None,
    authorization_waiter: AuthorizationWaiter | None = None,
) -> FastAPI:
    """Create the MINSH gateway for v3 hosts."""
    settings = settings or Settings.from_env()
    owners = OwnerStore(settings.database_path, settings.public_base_url)
    devices = device_store or DeviceStore(
        settings.database_path,
        public_base_url=settings.public_base_url,
    )
    minsh_keys = minsh_auth_key_store or ApiKeyStore(settings.database_path)
    waiter = authorization_waiter or AuthorizationWaiter()
    active_websockets: dict[str, _ActiveTunnelConnection] = {}
    router = Router(minsh_keys, settings, active_websockets)
    router.journal = Journal(owners)
    mcp_server = create_gateway(settings, router)
    interactive = create_gateway(settings, router, interactive=True)
    mcp_app = ChatTransport(mcp_server, interactive, router)
    runtime_lock = asyncio.Lock()
    enrollment_limiter = EnrollmentRateLimiter(
        window_seconds=settings.enrollment_rate_window_seconds,
        per_source_limit=settings.enrollment_rate_per_source,
        global_limit=settings.enrollment_rate_global,
        user_code_limit=settings.browser_code_attempts_per_source,
        principal_limit=settings.browser_code_attempts_per_principal,
        max_source_buckets=settings.enrollment_rate_max_source_buckets,
        max_principal_buckets=settings.enrollment_rate_max_principal_buckets,
    )

    def direct_peer(request: Request) -> str:
        """Return the direct peer address without trusting forwarding headers."""
        return request.client.host if request.client is not None else "unknown"

    async def mcp_principal_provider(request: Request):
        """Authenticate MCP requests with a MINSH-issued API key."""
        token = _bearer_token(request) or ""
        principal = await minsh_keys.authenticate(token)
        if token and not principal:
            router.journal.reject()
        return principal

    async def tunnel_from_request(request: Request, tunnel_id: str):
        token = _bearer_token(request)
        if not token:
            raise HTTPException(
                status_code=401, detail="Tunnel authentication required"
            )
        tunnel = await devices.authenticate_tunnel(tunnel_id, token)
        if tunnel is None:
            raise HTTPException(status_code=401, detail="Tunnel authentication failed")
        return tunnel

    async def cleanup_disconnected_tunnel(
        tunnel_id: str,
        websocket: WebSocket,
    ) -> None:
        """Invalidate only the connection generation that actually disconnected."""
        async with runtime_lock:
            active = active_websockets.get(tunnel_id)
            if active is None or active.websocket is not websocket:
                return
            active_websockets.pop(tunnel_id, None)
            await devices.mark_tunnel_offline(
                tunnel_id, credential_generation=active.credential_generation
            )

    async def invalidate_rotated_runtime(
        tunnel_id: str,
        new_credential_generation: int,
    ) -> None:
        """Close an older live runtime without invalidating a newer connection."""
        websocket: WebSocket | None = None
        async with runtime_lock:
            active = active_websockets.get(tunnel_id)
            if (
                active is not None
                and active.credential_generation >= new_credential_generation
            ):
                return
            if active is not None:
                active_websockets.pop(tunnel_id, None)
                websocket = active.websocket
            await devices.mark_tunnel_offline(
                tunnel_id, credential_generation=new_credential_generation
            )
        if websocket is not None:
            try:
                await websocket.close(code=4003, reason="Tunnel credential rotated")
            except RuntimeError:
                pass

    @asynccontextmanager
    async def lifespan(_: FastAPI) -> AsyncIterator[None]:
        with database_lock(settings.database_path):
            async with running():
                yield

    @asynccontextmanager
    async def running() -> AsyncIterator[None]:
        await devices.initialize()
        await minsh_keys.initialize()
        await owners.initialize()

        async def cleanup_loop() -> None:
            while True:
                await asyncio.sleep(settings.enrollment_cleanup_interval_seconds)
                await devices.cleanup_expired_enrollments()

        async def watch_revocations() -> None:
            # Console recovery runs in a separate process.
            while True:
                await asyncio.sleep(1)
                try:
                    for tunnel_id, generation in await owners.pending_closures():
                        await invalidate_rotated_runtime(tunnel_id, generation)
                        await owners.acknowledge(tunnel_id, generation)
                except Exception:
                    LOGGER.exception("Tunnel revocation retry pending")

        watcher = asyncio.create_task(watch_revocations())
        cleanup_task = asyncio.create_task(cleanup_loop())
        LOGGER.info(
            "minsh_server_started",
            extra={
                "event": "minsh_server_started",
                "host": settings.host,
                "port": settings.port,
                "version": settings.version,
            },
        )
        try:
            async with router.journal.running(), mcp_server.session_manager.run(), interactive.session_manager.run():
                try:
                    yield
                finally:
                    await mcp_app.close()
        finally:
            cleanup_task.cancel()
            watcher.cancel()
            await asyncio.gather(watcher, cleanup_task, return_exceptions=True)
            LOGGER.info("minsh_server_stopped", extra={"event": "minsh_server_stopped"})

    app = FastAPI(title="minsh_server", version=settings.version, lifespan=lifespan)

    @app.exception_handler(RequestValidationError)
    async def enrollment_validation_error(
        request: Request,
        exc: RequestValidationError,
    ) -> Response:
        if request.url.path in ENROLLMENT_ENDPOINTS:
            return enrollment_error(
                "INVALID_REQUEST",
                422,
                "The enrollment request is invalid.",
            )
        return await request_validation_exception_handler(request, exc)

    app.add_middleware(RequestSizeLimit)
    app.add_middleware(
        AuthenticationMiddleware,
        mcp_principal_provider=mcp_principal_provider,
        mcp_path_predicate=_is_mcp_request,
    )
    mount_admin(
        app,
        owners,
        devices,
        minsh_keys,
        waiter,
        enrollment_limiter,
        invalidate_rotated_runtime,
        router,
    )

    @app.get("/health", response_model=HealthResponse)
    async def health() -> HealthResponse:
        return HealthResponse(status="ok", service="minsh_server")

    @app.post("/v1/device-enrollments", response_model=EnrollmentResponse)
    async def create_device_enrollment(
        request: Request,
        payload: DeviceEnrollmentRequest,
    ) -> EnrollmentResponse:
        if not enrollment_limiter.allow_enrollment(direct_peer(request)):
            LOGGER.info(
                "enrollment_rate_limited", extra={"event": "enrollment_rate_limited"}
            )
            return enrollment_error(
                "RATE_LIMITED", 429, "Enrollment rate limit exceeded"
            )
        mode = EnrollmentMode(payload.mode)
        public_key = payload.candidate_public_key
        key_id = payload.key_id
        if mode is EnrollmentMode.NEW:
            decoded = decode_bytes(public_key or "", expected_length=32)
            if decoded is None:
                return enrollment_error(
                    "INVALID_REQUEST", 422, "Invalid enrollment key"
                )
            derived_key_id = key_id_for_public_key(decoded)
            if key_id is not None and key_id != derived_key_id:
                return enrollment_error(
                    "INVALID_REQUEST", 422, "Invalid enrollment key"
                )
            key_id = derived_key_id
        elif not payload.target_connector_id or not key_id or public_key:
            return enrollment_error(
                "INVALID_REQUEST", 422, "Invalid enrollment identity"
            )
        try:
            enrollment = await devices.create_enrollment(
                mode=mode,
                candidate_public_key=public_key,
                key_id=key_id,
                target_connector_id=payload.target_connector_id,
                expected_realm_id=payload.expected_realm_id,
                ttl_seconds=settings.enrollment_ttl_seconds,
                max_pending=settings.max_pending_enrollments,
                device=payload.device if payload else None,
            )
        except EnrollmentLimitReached:
            return enrollment_error("RATE_LIMITED", 429, "Enrollment capacity reached")
        except EnrollmentAlreadyPending:
            return enrollment_error(
                "ENROLLMENT_ALREADY_PENDING",
                409,
                "An enrollment is already pending.",
            )
        except ServerRealmChanged:
            return enrollment_error(
                "SERVER_REALM_CHANGED",
                409,
                "The MINSH control-plane realm has changed.",
            )
        except DeviceReauthFailed:
            return enrollment_error(
                "DEVICE_REAUTH_FAILED",
                400,
                "Device reauthentication failed.",
            )
        except ValueError:
            return enrollment_error(
                "INVALID_REQUEST", 422, "Invalid enrollment request."
            )
        except ServerStateInvalid:
            return enrollment_error(
                "SERVER_STATE_INVALID",
                500,
                "The MINSH control-plane state is invalid.",
            )
        LOGGER.info("enrollment_created", extra={"event": "enrollment_created"})
        return EnrollmentResponse(
            enrollment_id=enrollment.enrollment_id,
            mode=enrollment.mode,
            realm_id=enrollment.realm_id or "",
            key_id=enrollment.key_id,
            challenge=enrollment.challenge,
            device_code=enrollment.device_code,
            verification_uri=f"{settings.public_base_url}/device",
            expires_in=settings.enrollment_ttl_seconds,
            interval=3,
        )

    @app.post("/v1/device-enrollments/proof", response_model=EnrollmentResponse)
    async def prove_device_enrollment(
        payload: EnrollmentProofRequest,
    ) -> EnrollmentResponse:
        try:
            proof = await devices.verify_enrollment_proof(
                payload.device_code, payload.signature
            )
        except ServerStateInvalid:
            return enrollment_error(
                "SERVER_STATE_INVALID",
                500,
                "The MINSH control-plane state is invalid.",
            )
        if proof is None:
            return enrollment_error(
                "ENROLLMENT_PROOF_INVALID",
                400,
                "Enrollment proof is invalid or expired.",
            )
        LOGGER.info(
            "enrollment_proof_verified", extra={"event": "enrollment_proof_verified"}
        )
        if proof.user_code is None:
            return enrollment_error(
                "ENROLLMENT_PROOF_INVALID",
                400,
                "Enrollment proof is invalid or expired.",
            )
        return EnrollmentResponse(
            enrollment_id=proof.enrollment_id,
            mode=proof.mode,
            realm_id=proof.realm_id or "",
            connector_id=proof.connector_id,
            key_id=proof.key_id,
            challenge=proof.challenge,
            device_code=proof.device_code,
            user_code=format_pairing_code(proof.user_code),
            verification_uri=f"{settings.public_base_url}/device",
            expires_in=max(
                0, int((proof.expires_at - datetime.now(UTC)).total_seconds())
            ),
            interval=3,
        )

    @app.post("/v1/device-enrollments/token", response_model=TunnelTokenResponse)
    async def exchange_device_code(
        payload: TokenExchangeRequest,
    ) -> JSONResponse | TunnelTokenResponse:
        if not 0 <= payload.wait_seconds <= 30:
            return enrollment_error(
                "INVALID_REQUEST",
                422,
                "wait_seconds must be between 0 and 30.",
            )
        view = await devices.lookup_device_code(payload.device_code)
        if view is None:
            return enrollment_error(
                "ENROLLMENT_INVALID",
                400,
                "The enrollment is invalid or expired.",
            )
        if view.status.value != "AUTHORIZED" and payload.wait_seconds:
            await waiter.prepare(view.enrollment_id)
            refreshed = await devices.lookup_device_code(payload.device_code)
            if refreshed is not None:
                view = refreshed
        if view.status.value != "AUTHORIZED" and payload.wait_seconds:
            await waiter.wait(view.enrollment_id, payload.wait_seconds)
            view = await devices.lookup_device_code(payload.device_code)
        if view is None:
            return enrollment_error(
                "ENROLLMENT_INVALID",
                400,
                "The enrollment is invalid or expired.",
            )
        if view.status.value != "AUTHORIZED":
            try:
                realm_id = await devices.get_realm_id()
            except ServerStateInvalid:
                return enrollment_error(
                    "SERVER_STATE_INVALID",
                    500,
                    "The MINSH control-plane state is invalid.",
                )
            return JSONResponse(
                status_code=202,
                content={"status": "authorization_pending", "realm_id": realm_id},
            )
        try:
            issued = await devices.issue_access_token(
                payload.device_code,
                max_devices_per_principal=settings.max_devices_per_principal,
            )
        except DeviceQuotaExceeded:
            return enrollment_error(
                "DEVICE_QUOTA_EXCEEDED",
                403,
                "The device quota for this account has been reached.",
            )
        except DeviceReauthFailed:
            return enrollment_error(
                "DEVICE_REAUTH_FAILED",
                400,
                "Device reauthentication failed.",
            )
        except ServerStateInvalid:
            return enrollment_error(
                "SERVER_STATE_INVALID",
                500,
                "The MINSH control-plane state is invalid.",
            )
        if issued is None:
            return enrollment_error(
                "ENROLLMENT_INVALID",
                400,
                "The enrollment is invalid or expired.",
            )
        try:
            authorized, token = issued
        except TypeError, ValueError:
            return enrollment_error(
                "SERVER_STATE_INVALID",
                500,
                "The MINSH control-plane state is invalid.",
            )
        LOGGER.info(
            "device_enrollment_consumed",
            extra={"event": "enrollment_consumed"},
        )
        LOGGER.info(
            "device_created"
            if authorized.mode is EnrollmentMode.NEW
            else "device_reauthenticated",
            extra={
                "event": "device_created"
                if authorized.mode is EnrollmentMode.NEW
                else "device_reauthenticated"
            },
        )
        if authorized.mode is EnrollmentMode.REAUTH:
            LOGGER.info("tunnel_token_rotated", extra={"event": "tunnel_token_rotated"})
        if authorized.credential_rotated:
            await invalidate_rotated_runtime(
                authorized.tunnel_id,
                authorized.credential_generation,
            )
        return TunnelTokenResponse(
            status="authorized",
            connector_id=authorized.connector_id,
            tunnel_id=authorized.tunnel_id,
            token_type="Bearer",
            access_token=token,
            realm_id=authorized.realm_id,
        )

    @app.get("/v1/tunnels/{tunnel_id}")
    async def tunnel_metadata(tunnel_id: str, request: Request):
        return await tunnel_from_request(request, tunnel_id)

    @app.websocket("/v1/tunnels/{tunnel_id}/ws")
    async def tunnel_websocket(websocket: WebSocket, tunnel_id: str) -> None:
        """Promote a single authenticated WebSocket for each tunnel."""
        authorization = websocket.headers.get("authorization", "")
        scheme, _, token = authorization.partition(" ")
        tunnel = (
            await devices.authenticate_tunnel(tunnel_id, token)
            if scheme.lower() == "bearer" and token
            else None
        )
        if tunnel is None:
            await websocket.close(code=4401)
            return
        await websocket.accept()
        promoted = False
        try:
            try:
                raw = await asyncio.wait_for(websocket.receive(), 15)
                if raw["type"] == "websocket.disconnect":
                    return
                text = raw.get("text")
                if (
                    not text
                    or len(text.encode("utf-8")) > settings.max_runtime_payload_bytes
                ):
                    raise ValueError
                hello = json.loads(text)
                if (
                    not isinstance(hello, dict)
                    or type(hello.get("v")) is not int
                    or hello["v"] != 3
                    or hello.get("type") != "hello"
                ):
                    raise ValueError
                metadata = DeviceMetadata.model_validate(hello.get("device"))
                permissions = hello.get("permissions", 0)
                if type(permissions) is not int or permissions not in (0, 1, 2):
                    raise ValueError
                version = hello.get("version", "")
                if (
                    not isinstance(version, str)
                    or len(version) > 64
                    or not metadata.name.isprintable()
                    or "/" in metadata.name
                    or "\\" in metadata.name
                ):
                    raise ValueError
            except TimeoutError, ValueError, RecursionError:
                await websocket.close(code=4400)
                return

            # Recheck credentials at promotion, after the peer sent its hello.
            async with runtime_lock:
                if not await devices.mark_tunnel_online(
                    tunnel_id,
                    credential_generation=tunnel.credential_generation,
                    metadata=metadata,
                ):
                    await websocket.close(code=4401)
                    return
                previous = active_websockets.get(tunnel_id)
                active_websockets[tunnel_id] = _ActiveTunnelConnection(
                    websocket=websocket,
                    credential_generation=tunnel.credential_generation,
                )
                promoted = True
            if previous is not None:
                with suppress(RuntimeError):
                    await previous.websocket.close(
                        code=4001, reason="Superseded by a newer connection"
                    )
            await router.serve(
                websocket, tunnel, metadata, version,
                inventory=hello.get("inventory"), client=hello.get("client"),
                permissions=permissions,
                elicitation=permissions == 2 and hello.get("elicitation") is True,
            )
        except WebSocketDisconnect:
            return
        finally:
            if promoted:
                await cleanup_disconnected_tunnel(tunnel_id, websocket)

    async def mcp_root_app(scope: dict[str, Any], receive: Any, send: Any) -> None:
        """Expose the MCP handler at the public root while retaining /mcp."""
        if scope["type"] == "http" and scope.get("path") == "/":
            scope = dict(scope)
            scope["path"] = "/mcp"
            scope["raw_path"] = b"/mcp"
        # FastMCP's DNS-rebinding protection validates Host separately, but
        # treats Origin as a static allowlist. Browser Origin is not an MCP
        # authorization boundary, so leave Host validation intact and remove
        # only Origin before the transport performs its check.
        if scope["type"] == "http":
            scope = dict(scope)
            scope["headers"] = [
                header
                for header in scope.get("headers", [])
                if header[0].lower() != b"origin"
            ]
        await mcp_app(scope, receive, send)

    mcp_cors_app = CORSMiddleware(
        mcp_root_app,
        allow_origins=["*"],
        allow_methods=["GET", "POST", "OPTIONS"],
        allow_headers=[
            "Accept",
            "Authorization",
            "Content-Type",
            "MCP-Protocol-Version",
            "Mcp-Method",
            "Mcp-Name",
            "MCP-Session-Id",
        ],
        expose_headers=["MCP-Session-Id"],
        allow_credentials=False,
    )
    app.mount("/", mcp_cors_app)
    return app


settings = Settings.from_env()
app = create_app(settings)


async def provision(config: Settings, wipe: bool):
    owners = OwnerStore(config.database_path, config.public_base_url)
    devices = DeviceStore(config.database_path, config.public_base_url)
    with database_lock(config.database_path):
        if wipe:
            with closing(sqlite3.connect(config.database_path)) as db, db:
                tables = {
                    r[0]
                    for r in db.execute(
                        "SELECT name FROM sqlite_master WHERE type='table'"
                    )
                }
                if "minsh_metadata" not in tables:
                    raise OwnerError("Refusing to erase an unrecognized database.")
                db.execute("PRAGMA secure_delete=ON")
                db.execute("BEGIN EXCLUSIVE")
                for name in (
                    "minsh_host_grants",
                    "minsh_aliases",
                    "minsh_counts",
                    "tools",
                    "services",
                    "enrollments",
                    "device_keys",
                    "tunnels",
                    "connectors",
                    "minsh_jobs",
                    "minsh_auth_keys",
                    "minsh_metadata",
                    "passkeys",
                    "admin_sessions",
                    "minsh_owner",
                    "tunnel_closures",
                    "devices",
                    "registration_sessions",
                ):
                    db.execute(f"DROP TABLE IF EXISTS {name}")
        await devices.initialize()
        await ApiKeyStore(config.database_path).initialize()
        await owners.initialize()
        return await owners.bootstrap()


def main(argv: list[str] | None = None) -> int:
    """Run the MINSH HTTP server."""
    import uvicorn

    os.umask(0o077)
    parser = argparse.ArgumentParser(
        description="Run MINSH Server. Run init once in a private terminal.",
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    parser.add_argument(
        "--version", action="version", version=f"minsh-server {build_identity()}"
    )
    parser.add_argument(
        "command",
        nargs="?",
        choices=("start", "stop", "init", "setup", "recover", "restore"),
    )
    parser.add_argument(
        "-d",
        "--detach",
        action="store_true",
        help="start the server as a detached persistent process",
    )
    reset_group = parser.add_mutually_exclusive_group()
    reset_group.add_argument(
        "--init",
        action="store_true",
        help="Initialize a new installation and start in the foreground",
    )
    reset_group.add_argument(
        "--reset-devices",
        action="store_true",
        help="Reset device and connector state while preserving the owner and API keys",
    )
    parser.add_argument(
        "--wipe", action="store_true", help="Erase all MINSH data with init"
    )
    parser.add_argument(
        "--reason",
        choices=("lost", "compromised"),
        help="Recovery reason (defaults to compromised)",
    )
    parser.add_argument(
        "--backup",
        type=Path,
        help="Private SQLite backup for restore into a new database",
    )
    args = parser.parse_args(argv)
    if (args.command == "restore") != (args.backup is not None):
        parser.error("Use restore --backup FILE for offline restoration")
    if args.reason and args.command != "recover":
        parser.error("--reason requires recover")
    if args.wipe and args.command != "init":
        parser.error("--wipe requires init")
    if args.init and args.command is not None:
        parser.error("--init cannot be combined with a command")
    if args.command in {"init", "setup", "recover", "restore"} or args.init:
        if args.detach or args.reset_devices:
            parser.error("Owner commands require a foreground terminal")
        if not sys.stdout.isatty() or not sys.stdin.isatty():
            parser.error("Use a private interactive terminal")
        load_environment()
        config = Settings.from_env()
        store = OwnerStore(config.database_path, config.public_base_url)
        try:
            if args.command == "init" or args.init:
                if (
                    args.wipe
                    and input(
                        f"Erase all MINSH data in {config.database_path}? Type ERASE: "
                    )
                    != "ERASE"
                ):
                    raise OwnerError("Initialization cancelled.")
                link, phrase = asyncio.run(provision(config, args.wipe))
                print(
                    "Save this recovery passphrase offline. It cannot be displayed again."
                )
                print(phrase)
            else:
                phrase = getpass.getpass("Recovery passphrase: ")
                if args.command == "restore":
                    link = asyncio.run(restore(config, args.backup, phrase))
                    print(
                        "Backup restored. Register a new passkey, re-pair hosts and issue new API keys."
                    )
                else:
                    reason = (
                        "setup"
                        if args.command == "setup"
                        else args.reason or "compromised"
                    )
                    link = asyncio.run(store.issue_link(reason, phrase))
        except (OwnerError, EOFError) as exc:
            print(str(exc), file=sys.stderr)
            return 1
        print(f"MINSH owner link (valid for 10 minutes): {link}", flush=True)
        if not args.init:
            return 0

    if args.command == "stop":
        if args.detach or args.init or args.reset_devices:
            parser.error("stop does not accept -d, --init, or --reset-devices")
        try:
            result = stop(get_paths())
        except DaemonError as exc:
            print(f"Error: {exc}", file=sys.stderr)
            return 1
        if result.pid is None:
            print("MINSH is not running.")
        elif result.stale:
            print("MINSH was not running; removed stale PID file.")
        else:
            print("MINSH stopped.")
        return 0

    if args.detach:
        child_args = []
        if args.reset_devices:
            child_args.append("--reset-devices")
        try:
            pid = start_detached(
                [sys.executable, "-m", "minsh_server", *child_args],
                get_paths(),
            )
        except DaemonError as exc:
            print(f"Error: {exc}", file=sys.stderr)
            return 1
        paths = get_paths()
        print("MINSH started in detached mode")
        print(f"PID: {pid}")
        print(f"Log: {paths.log_file}")
        return 0

    load_environment()
    runtime_settings = Settings.from_env()
    if args.reset_devices:
        store = DeviceStore(runtime_settings.database_path)
        with database_lock(runtime_settings.database_path):
            asyncio.run(store.initialize())
            asyncio.run(store.reset())

    configure_logging()
    uvicorn.run(
        create_app(runtime_settings),
        host=runtime_settings.host,
        port=runtime_settings.port,
        log_config=None,
        access_log=False,
        proxy_headers=False,
        ws_max_size=(8 << 20) + 65536,
    )
    return 0


def format_pairing_code(pairing_code: str) -> str:
    """Format an eight-digit pairing code for human display."""
    return f"{pairing_code[:4]}-{pairing_code[4:]}"
