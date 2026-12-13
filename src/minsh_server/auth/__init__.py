"""Bind only authenticated MCP requests to a principal."""

from contextvars import ContextVar
from starlette.requests import Request
from starlette.responses import PlainTextResponse

from minsh_server.models import Principal

CURRENT_PRINCIPAL: ContextVar[Principal] = ContextVar("minsh_server_current_principal")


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
