"""Form elicitation for session-based MCP and the 2026 HTTP retry protocol."""

import asyncio
import json
import secrets
from dataclasses import dataclass
from hashlib import sha256
from time import monotonic

from mcp.server.auth.middleware.bearer_auth import AuthenticatedUser
from mcp.server.auth.provider import AccessToken
from mcp.server.transport_security import TransportSecurityMiddleware
from starlette.requests import Request
from starlette.responses import JSONResponse, Response

from .auth import current_principal
from .router import FORM, accepted, fail
from .shell_stats import CORRECTS, ERROR_ID

VERSION = "2026-07-28"
META = "io.modelcontextprotocol/"
SERVICE_METHODS = ("server/discover", "initialize", "notifications/initialized", "tools/list", "ping")


def rpc_error(chunk):
    """Read only the envelope of a complete JSON or SDK SSE message, never its error text."""
    if len(chunk) > 65536 or b'"error"' not in chunk:
        return False
    for data in ([chunk] if chunk.lstrip().startswith(b"{") else
                 [line[5:] for line in chunk.splitlines() if line.startswith(b"data:")]):
        try:
            packet = json.loads(data)
        except (ValueError, RecursionError):
            continue
        if isinstance(packet, dict) and "error" in packet and "result" not in packet:
            return True
    return False


def supports_form(caps):
    value = caps.get("elicitation") if isinstance(caps, dict) else None
    return isinstance(value, dict) and (not value or isinstance(value.get("form"), dict))


@dataclass
class Pending:
    owner: tuple
    command: bytes
    original_id: str | int
    answer: asyncio.Future
    task: asyncio.Task


class ChatTransport:
    """Keep legacy stateless clients unchanged. Only form clients need a session."""

    def __init__(self, gateway, interactive, router):
        self.gateway = gateway
        self.router = router
        self.legacy = gateway.streamable_http_app()
        self.forms = interactive.streamable_http_app()
        self.security = TransportSecurityMiddleware(gateway.settings.transport_security)
        self.pending: dict[str, Pending] = {}

    async def close(self):
        tasks = [p.task for p in self.pending.values()]
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        self.pending.clear()

    async def __call__(self, scope, receive, send):
        if scope["type"] != "http" or scope["path"] not in ("/mcp", "/mcp/"):
            return await self.legacy(scope, receive, send)
        request = Request(scope, receive)
        session = "mcp-session-id" in request.headers
        modern = request.headers.get("mcp-protocol-version") == VERSION
        if request.method != "POST":
            if modern:
                return await Response(status_code=400)(scope, receive, send)
            return await self._sdk(scope, receive, send, session)
        # Parse once for routing, including tools/list on an interactive session.
        body = await request.body()
        try:
            rpc = json.loads(body)
        except (ValueError, RecursionError):
            rpc = None
        method = rpc.get("method") if isinstance(rpc, dict) else None
        principal = current_principal()
        journal = self.router.journal
        started = monotonic()
        # Never copy an arbitrary method, correlation ID, argument or error into telemetry.
        event = {"id": secrets.token_hex(16), "key": principal.key_id, "kind": "protocol",
                 "action": method if method in (*SERVICE_METHODS, "tools/call") else "rpc",
                 "sent": False, "returned": False}
        service = method in SERVICE_METHODS
        if journal and service:
            journal.publish(principal.id, event, "received")
        status = 0
        failed = False

        async def observe(message):
            nonlocal status, failed
            if message["type"] == "http.response.start":
                status = message["status"]
            elif message["type"] == "http.response.body":
                failed |= rpc_error(message.get("body", b""))
            await send(message)

        try:
            if modern:
                if session:
                    response = Response(status_code=400)
                else:
                    error = await self.security.validate_request(request, is_post=True)
                    response = error or await self.modern(request, rpc)
                return await response(scope, receive, observe)
            if not session and method == "initialize":
                params = rpc.get("params")
                session = isinstance(params, dict) and supports_form(params.get("capabilities"))
            # RequestSizeLimit has already bounded the body. Replay it once
            # to the SDK, keeping the original disconnect channel intact.
            async def replay():
                nonlocal body
                if body is None:
                    return await receive()
                data, body = body, None
                return {"type": "http.request", "body": data, "more_body": False}

            return await self._sdk(scope, replay, observe, session)
        finally:
            # Router.invoke owns logical tool outcomes, including Ask continuations.
            # A normal tool result with isError is still a valid protocol response.
            rejected = failed or not 200 <= status < 300
            if journal and (service or rejected):
                event.update(http=status, duration=round((monotonic() - started) * 1000, 3),
                             outcome="error" if rejected else "success",
                             reason="rpc_error" if failed else "http_error" if rejected else "responded")
                journal.publish(principal.id, event, "finished")

    async def _sdk(self, scope, receive, send, session):
        if session:
            # The SDK binds its session to client_id and subject. Never pass
            # the original bearer credential into the session store.
            principal = current_principal()
            user = AuthenticatedUser(AccessToken(
                token="", client_id=principal.key_id, subject=principal.id, scopes=[]
            ))
            return await self.forms({**scope, "user": user}, receive, send)
        return await self.legacy(scope, receive, send)

    async def modern(self, request, rpc):
        """The pinned Python SDK only serves the pre-2026 wire format."""
        rid = rpc.get("id") if isinstance(rpc, dict) else None

        def error(code, message, status=400):
            return JSONResponse({"jsonrpc": "2.0", "id": rid,
                                 "error": {"code": code, "message": message}}, status)

        if type(rid) not in (int, str) or rpc.get("jsonrpc") != "2.0":
            return error(-32600, "Invalid request")
        method = rpc.get("method")
        params = rpc.get("params")
        meta = params.get("_meta") if isinstance(params, dict) else None
        if not isinstance(meta, dict) or not isinstance(method, str):
            return error(-32602, "Missing method or request metadata")
        caps = meta.get(META + "clientCapabilities")
        if not isinstance(caps, dict) or not isinstance(meta.get(META + "clientInfo"), dict):
            return error(-32602, "Missing client metadata")
        if (request.headers.get("mcp-method") != method or meta.get(META + "protocolVersion") != VERSION
                or method == "tools/call" and request.headers.get("mcp-name") != params.get("name")):
            return error(-32020, "Header mismatch")
        if method == "server/discover":
            result = {"supportedVersions": [VERSION], "capabilities": {"tools": {}},
                      "instructions": self.gateway.instructions}
        elif method == "tools/list":
            result = {"tools": [tool.model_dump(mode="json", by_alias=True, exclude_none=True)
                                for tool in await self.gateway.list_tools()]}
        elif method == "tools/call":
            args = params.get("arguments")
            if (params.get("name") != "minsh" or not isinstance(args, dict)
                    or set(args) != {"command"} or not isinstance(args["command"], str)
                    or len(args["command"]) > 65536):
                return error(-32602, "Invalid tool call")
            result = await self.call(params, rid, supports_form(caps))
        elif method == "ping":
            result = {}
        else:
            return error(-32601, "Method not found", 404)
        if method in ("server/discover", "tools/list"):
            # Required on cacheable results in 2026-07-28. Do not share across keys.
            result.update(cacheScope="private", ttlMs=0)
        result.setdefault("resultType", "complete")
        error_id = (result.get("_meta") or {}).get(ERROR_ID)
        result["_meta"] = {META + "serverInfo": {"name": "MINSH", "version": self.router.settings.version}}
        if error_id:
            result["_meta"][ERROR_ID] = error_id
        return JSONResponse({"jsonrpc": "2.0", "id": rid, "result": result},
                            headers={"Cache-Control": "no-store"})

    async def call(self, params, rid, supports):
        """Bridge two HTTP requests to a single in-flight host invocation.

        The first request returns either a result or an opaque continuation.
        The second can only resolve the waiting decision. The host deadline
        bounds the wait even if the application never sends a response.
        """
        principal = current_principal()
        owner = (principal.id, principal.key_id)
        command = params["arguments"]["command"]
        digest = sha256(command.encode()).digest()

        def finish(result):
            return result.model_dump(mode="json", by_alias=True, exclude_none=True)

        if "requestState" in params or "inputResponses" in params:
            token = params.get("requestState")
            p = self.pending.get(token) if isinstance(token, str) else None
            if not p or p.owner != owner or p.answer.done():
                return finish(fail("Approval unavailable or expired"))
            # Consume before the first await. Resume the original host call,
            # never start a second call with client-supplied arguments.
            del self.pending[token]
            responses = params.get("inputResponses")
            p.answer.set_result(
                supports and p.original_id != rid and digest == p.command
                and isinstance(responses, dict) and set(responses) == {"approval"}
                and accepted(responses["approval"])
            )
            return finish(await p.task)

        corrects = params.get("_meta", {}).get(CORRECTS)
        if not supports:
            return finish(await self.router.invoke(command, public=True, corrects=corrects))
        loop = asyncio.get_running_loop()
        prompt, answer = loop.create_future(), loop.create_future()

        async def confirm(message):
            prompt.set_result(message)
            return await answer

        task = asyncio.create_task(self.router.invoke(command, confirm, public=True, corrects=corrects))
        try:
            await asyncio.wait((task, prompt), return_when=asyncio.FIRST_COMPLETED)
            if task.done():
                return finish(task.result())
            token = secrets.token_urlsafe(32)
            self.pending[token] = Pending(owner, digest, rid, answer, task)

            def discard(done):
                self.pending.pop(token, None)
                if not done.cancelled():
                    done.exception()

            task.add_done_callback(discard)
            return {"resultType": "input_required", "requestState": token,
                    "inputRequests": {"approval": {"method": "elicitation/create", "params": {
                        "mode": "form", "message": prompt.result(), "requestedSchema": FORM,
                    }}}}
        except BaseException:
            task.cancel()
            raise
