"""Application configuration."""

import os
from dataclasses import dataclass
from urllib.parse import urlparse

from dotenv import load_dotenv

from minsh_server import __version__


def load_environment() -> None:
    """Load local .env values without overriding process environment."""
    path = os.getenv("MINSH_ENV_FILE")
    if path and not os.path.isfile(path):
        raise ValueError("MINSH_ENV_FILE must point to a readable file")
    load_dotenv(path or ".env", interpolate=False)


@dataclass(frozen=True, slots=True)
class Settings:
    """Runtime settings loaded from environment variables."""

    host: str = "0.0.0.0"
    port: int = 3600
    version: str = __version__
    database_path: str = "minsh.db"
    public_base_url: str = "http://localhost:3600"
    enrollment_ttl_seconds: int = 600
    enrollment_cleanup_interval_seconds: int = 60
    max_pending_enrollments: int = 100
    max_devices_per_principal: int = 10
    enrollment_rate_window_seconds: int = 60
    enrollment_rate_per_source: int = 20
    enrollment_rate_global: int = 200
    browser_code_attempts_per_source: int = 20
    browser_code_attempts_per_principal: int = 20
    enrollment_rate_max_source_buckets: int = 4096
    enrollment_rate_max_principal_buckets: int = 4096
    max_runtime_payload_bytes: int = 262144
    max_in_flight_commands: int = 100
    max_device_in_flight: int = 100
    upstream_keepalive_seconds: int = 15
    # Legacy alias retained for callers that still construct Settings directly.
    request_timeout_seconds: int | None = None
    request_execution_timeout_seconds: int | None = None

    @classmethod
    def from_env(cls) -> Settings:
        """Build settings from MINSH_* environment variables."""
        defaults = cls()
        host = os.getenv("MINSH_HOST", defaults.host).strip()
        version = os.getenv("MINSH_VERSION", defaults.version).strip()
        port_value = os.getenv("MINSH_PORT", str(defaults.port)).strip()
        database_path = _env_value("MINSH_DB", None, defaults.database_path)
        public_base_url = _env_value(
            "MINSH_PUBLIC_BASE_URL", None, defaults.public_base_url
        ).rstrip("/")

        if not host:
            raise ValueError("MINSH_HOST must not be empty")
        if not version:
            raise ValueError("MINSH_VERSION must not be empty")
        if not database_path:
            raise ValueError("MINSH_DB must not be empty")
        parsed_public_url = urlparse(public_base_url)
        if (
            parsed_public_url.scheme not in {"http", "https"}
            or not parsed_public_url.netloc
            or parsed_public_url.path not in {"", "/"}
            or parsed_public_url.query
            or parsed_public_url.fragment
        ):
            raise ValueError("MINSH_PUBLIC_BASE_URL must be an absolute HTTP(S) URL")
        try:
            port = int(port_value)
        except ValueError as exc:
            raise ValueError("MINSH_PORT must be an integer") from exc
        if not 1 <= port <= 65535:
            raise ValueError("MINSH_PORT must be between 1 and 65535")
        legacy_request_timeout = _env_optional_int(
            "MINSH_REQUEST_TIMEOUT_SECONDS", defaults.request_timeout_seconds
        )
        if "MINSH_REQUEST_EXECUTION_TIMEOUT_SECONDS" in os.environ:
            request_execution_timeout = _env_optional_int(
                "MINSH_REQUEST_EXECUTION_TIMEOUT_SECONDS",
                defaults.request_execution_timeout_seconds,
            )
        else:
            request_execution_timeout = defaults.request_execution_timeout_seconds
        if (
            "MINSH_REQUEST_EXECUTION_TIMEOUT_SECONDS" not in os.environ
            and request_execution_timeout is None
        ):
            request_execution_timeout = legacy_request_timeout
        if request_execution_timeout is not None and request_execution_timeout <= 0:
            raise ValueError("MINSH_REQUEST_EXECUTION_TIMEOUT_SECONDS must be positive")
        upstream_keepalive_seconds = _env_int(
            "MINSH_UPSTREAM_KEEPALIVE_SECONDS",
            defaults.upstream_keepalive_seconds,
        )
        if upstream_keepalive_seconds <= 0:
            raise ValueError("MINSH_UPSTREAM_KEEPALIVE_SECONDS must be positive")
        numeric_settings = {
            "enrollment_ttl_seconds": _env_int(
                "MINSH_ENROLLMENT_TTL_SECONDS", defaults.enrollment_ttl_seconds
            ),
            "enrollment_cleanup_interval_seconds": _env_int(
                "MINSH_ENROLLMENT_CLEANUP_INTERVAL_SECONDS",
                defaults.enrollment_cleanup_interval_seconds,
            ),
            "max_pending_enrollments": _env_int(
                "MINSH_MAX_PENDING_ENROLLMENTS", defaults.max_pending_enrollments
            ),
            "max_devices_per_principal": _env_int(
                "MINSH_MAX_DEVICES_PER_PRINCIPAL", defaults.max_devices_per_principal
            ),
            "enrollment_rate_window_seconds": _env_int(
                "MINSH_ENROLLMENT_RATE_WINDOW_SECONDS",
                defaults.enrollment_rate_window_seconds,
            ),
            "enrollment_rate_per_source": _env_int(
                "MINSH_ENROLLMENT_RATE_PER_SOURCE", defaults.enrollment_rate_per_source
            ),
            "enrollment_rate_global": _env_int(
                "MINSH_ENROLLMENT_RATE_GLOBAL", defaults.enrollment_rate_global
            ),
            "browser_code_attempts_per_source": _env_int(
                "MINSH_BROWSER_CODE_ATTEMPTS_PER_SOURCE",
                defaults.browser_code_attempts_per_source,
            ),
            "browser_code_attempts_per_principal": _env_int(
                "MINSH_BROWSER_CODE_ATTEMPTS_PER_PRINCIPAL",
                defaults.browser_code_attempts_per_principal,
            ),
            "enrollment_rate_max_source_buckets": _env_int(
                "MINSH_ENROLLMENT_RATE_MAX_SOURCE_BUCKETS",
                defaults.enrollment_rate_max_source_buckets,
            ),
            "enrollment_rate_max_principal_buckets": _env_int(
                "MINSH_ENROLLMENT_RATE_MAX_PRINCIPAL_BUCKETS",
                defaults.enrollment_rate_max_principal_buckets,
            ),
            "max_device_in_flight": _env_int(
                "MINSH_MAX_DEVICE_IN_FLIGHT", defaults.max_device_in_flight
            ),
        }
        if any(value <= 0 for value in numeric_settings.values()):
            raise ValueError("Enrollment limits and intervals must be positive")
        return cls(
            host=host,
            port=port,
            version=version,
            database_path=database_path,
            public_base_url=public_base_url,
            upstream_keepalive_seconds=upstream_keepalive_seconds,
            request_timeout_seconds=legacy_request_timeout,
            request_execution_timeout_seconds=request_execution_timeout,
            **numeric_settings,
        )


def _env_value(name: str, legacy_name: str | None, default: str) -> str:
    """Read a canonical environment variable with a legacy fallback."""
    value = os.getenv(name)
    if not value and legacy_name:
        value = os.getenv(legacy_name)
    return (value or default).strip()


def _env_int(name: str, default: int) -> int:
    """Read one positive integer setting from the environment."""
    value = os.getenv(name, str(default)).strip()
    try:
        return int(value)
    except ValueError as exc:
        raise ValueError(f"{name} must be an integer") from exc


def _env_optional_int(name: str, default: int | None) -> int | None:
    """Read an optional positive integer; empty, null, and none disable it."""
    value = os.getenv(name)
    if value is None:
        return default
    value = value.strip()
    if value.lower() in {"", "none", "null", "off", "disabled"}:
        return None
    try:
        return int(value)
    except ValueError as exc:
        raise ValueError(f"{name} must be an integer or null") from exc
