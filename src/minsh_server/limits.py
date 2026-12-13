"""Small process-local limits for public enrollment endpoints."""

from collections import deque
from time import monotonic

from starlette.responses import PlainTextResponse


class RequestSizeLimit:
    """Bound JSON requests, including chunked uploads, before decoding."""

    def __init__(self, app, maximum: int = 512 * 1024):
        self.app = app
        self.maximum = maximum

    async def __call__(self, scope, receive, send):
        if scope["type"] != "http" or scope["method"] not in {"POST", "PUT", "PATCH"}:
            return await self.app(scope, receive, send)
        body = bytearray()
        while True:
            chunk = await receive()
            if chunk["type"] == "http.disconnect":
                return
            data = chunk.get("body", b"")
            if len(body) + len(data) > self.maximum:
                return await PlainTextResponse("Request too large", 413)(scope, receive, send)
            body.extend(data)
            if not chunk.get("more_body"):
                break

        async def replay():
            nonlocal body
            if body is None:
                return await receive()
            payload = bytes(body)
            body = None
            return {"type": "http.request", "body": payload, "more_body": False}

        return await self.app(scope, replay, send)


class EnrollmentRateLimiter:
    """Bound enrollment attempts without trusting proxy-supplied headers."""

    def __init__(
        self,
        *,
        window_seconds: float = 60,
        per_source_limit: int = 20,
        global_limit: int = 200,
        user_code_limit: int = 20,
        principal_limit: int = 20,
        max_source_buckets: int = 4096,
        max_principal_buckets: int = 4096,
    ) -> None:
        self.window_seconds = window_seconds
        self.per_source_limit = per_source_limit
        self.global_limit = global_limit
        self.user_code_limit = user_code_limit
        self.principal_limit = principal_limit
        self.max_source_buckets = max_source_buckets
        self.max_principal_buckets = max_principal_buckets
        self._enrollment_global: deque[float] = deque()
        self._user_code_global: deque[float] = deque()
        self._enrollment_sources: dict[str, deque[float]] = {}
        self._user_code_sources: dict[str, deque[float]] = {}
        self._principal_attempts: dict[str, deque[float]] = {}

    def allow_enrollment(self, source: str) -> bool:
        """Allow one anonymous enrollment creation attempt."""
        return self._allow(source, self._enrollment_global, self.global_limit,
                           self._enrollment_sources, self.per_source_limit,
                           self.max_source_buckets)

    def allow_user_code(self, source: str) -> bool:
        """Allow one browser code attempt from a direct peer."""
        return self._allow(source, self._user_code_global, self.global_limit,
                           self._user_code_sources, self.user_code_limit,
                           self.max_source_buckets)

    def allow_user_code_principal(self, principal_id: str) -> bool:
        """Allow one browser code attempt for an authenticated principal."""
        return self._allow(
            principal_id,
            None,
            None,
            self._principal_attempts,
            self.principal_limit,
            self.max_principal_buckets,
        )

    @property
    def source_bucket_count(self) -> int:
        """Return the number of retained direct-peer buckets."""
        return len(self._enrollment_sources) + len(self._user_code_sources)

    @property
    def principal_bucket_count(self) -> int:
        """Return the number of retained principal buckets."""
        return len(self._principal_attempts)

    def _allow(
        self,
        source: str,
        global_events: deque[float] | None,
        global_limit: int | None,
        keyed_events: dict[str, deque[float]],
        keyed_limit: int,
        max_buckets: int,
    ) -> bool:
        now = monotonic()
        cutoff = now - self.window_seconds
        if global_events is not None and global_limit is not None:
            self._prune(global_events, cutoff)
            if len(global_events) >= global_limit:
                return False
        for key in list(keyed_events):
            bucket = keyed_events[key]
            self._prune(bucket, cutoff)
            if not bucket:
                keyed_events.pop(key, None)
        events = keyed_events.get(source)
        if events is None:
            if len(keyed_events) >= max_buckets:
                return False
            events = deque()
            keyed_events[source] = events
        self._prune(events, cutoff)
        if len(events) >= keyed_limit:
            return False
        if global_events is not None:
            global_events.append(now)
        events.append(now)
        return True

    @staticmethod
    def _prune(events: deque[float], cutoff: float) -> None:
        while events and events[0] <= cutoff:
            events.popleft()
