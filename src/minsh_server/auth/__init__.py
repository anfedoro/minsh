"""Bind only authenticated MCP requests to a principal."""

from contextvars import ContextVar
from starlette.requests import Request
from starlette.responses import PlainTextResponse, RedirectResponse

from minsh_server.models import Principal

CURRENT_PRINCIPAL: ContextVar[Principal] = ContextVar("minsh_server_current_principal")


def _owner_navigation(request: Request) -> bool:
    """Keep the original root transport for callers, including unauthenticated SSE."""
    headers = request.headers
    if (
        request.method != "GET"
        or request.url.path != "/"
        or headers.get("sec-fetch-mode", "navigate") != "navigate"
        or "authorization" in headers
        or "last-event-id" in headers
        or any(name.startswith("mcp-") for name in headers)
    ):
        return False
    html = False
    for line in headers.getlist("accept"):
        for value in line.lower().split(","):
            media, *params = map(str.strip, value.split(";"))
            if media in {"text/event-stream", "application/json"}:
                return False
            if media == "text/html":
                try:
                    html = all(0 < float(p[2:]) <= 1 for p in params if p.startswith("q="))
                except ValueError:
                    return False
    return html


class AuthenticationMiddleware:
    def __init__(self, app, mcp_principal_provider, mcp_path_predicate):
        self.app = app
        self.provider = mcp_principal_provider
        self.is_mcp = mcp_path_predicate

    async def __call__(self, scope, receive, send):
        if scope["type"] != "http" or scope["method"] == "OPTIONS":
            return await self.app(scope, receive, send)
        request = Request(scope, receive=receive)
        if not self.is_mcp(request):
            return await self.app(scope, receive, send)
        if _owner_navigation(request):
            return await RedirectResponse("/admin", 303, headers={
                "Cache-Control": "no-store",
                "Referrer-Policy": "no-referrer",
            })(scope, receive, send)
        principal = await self.provider(request)
        if principal is None:
            response = PlainTextResponse(
                "MCP authentication required", 401, headers={"WWW-Authenticate": "Bearer"}
            )
            return await response(scope, receive, send)
        request.state.principal = principal
        token = CURRENT_PRINCIPAL.set(principal)
        try:
            await self.app(scope, receive, send)
        finally:
            CURRENT_PRINCIPAL.reset(token)


def current_principal() -> Principal:
    """Fail closed outside an authenticated request."""
    return CURRENT_PRINCIPAL.get()
