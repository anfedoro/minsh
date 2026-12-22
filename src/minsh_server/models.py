"""API models."""

from datetime import datetime
from enum import Enum
from typing import Literal

from pydantic import AliasChoices, BaseModel, Field


class Principal(BaseModel):
    """Authenticated request principal."""

    id: str
    key_id: str | None = None


class EnrollmentStatus(str, Enum):
    """Device enrollment lifecycle status."""

    CHALLENGE = "CHALLENGE"
    PENDING_AUTH = "PENDING_AUTH"
    AUTHORIZED = "AUTHORIZED"
    CONSUMED = "CONSUMED"
    EXPIRED = "EXPIRED"
    REVOKED = "REVOKED"


class EnrollmentMode(str, Enum):
    """Whether an enrollment creates a new device or re-authenticates one."""

    NEW = "NEW"
    REAUTH = "REAUTH"


class TunnelStatus(str, Enum):
    """Runtime tunnel lifecycle status."""

    PENDING = "PENDING"
    ACTIVE = "ACTIVE"
    OFFLINE = "OFFLINE"


class TunnelCredentialStatus(str, Enum):
    """Credential/enrollment state for a tunnel bearer token."""

    PENDING = "PENDING"
    ACTIVE = "ACTIVE"
    REVOKED = "REVOKED"


class ApiKeyMetadata(BaseModel):
    key_id: str
    display_prefix: str
    label: str
    agent_name: str = ""
    created_at: datetime
    revoked_at: datetime | None = None
    last_used_at: datetime | None = None


class EnrollmentSecrets(BaseModel):
    """One-time enrollment output containing secrets only at creation time."""

    enrollment_id: str
    mode: EnrollmentMode
    connector_id: str | None = None
    tunnel_id: str | None = None
    key_id: str
    challenge: str
    device_code: str
    user_code: str | None = None
    realm_id: str | None = None
    created_at: datetime
    expires_at: datetime


class EnrollmentView(BaseModel):
    """Non-secret enrollment state used internally by token exchange."""

    enrollment_id: str
    mode: EnrollmentMode
    connector_id: str | None = None
    tunnel_id: str | None = None
    key_id: str | None = None
    realm_id: str | None = None
    status: EnrollmentStatus
    expires_at: datetime
    credential_generation: int = 0
    credential_rotated: bool = False


class EnrollmentResponse(BaseModel):
    """Public device enrollment response."""

    enrollment_id: str
    mode: EnrollmentMode
    connector_id: str | None = None
    tunnel_id: str | None = None
    key_id: str
    realm_id: str
    challenge: str
    device_code: str
    user_code: str | None = None
    verification_uri: str
    expires_in: int
    interval: int


class DeviceEnrollmentRequest(BaseModel):
    """Client-supplied enrollment mode, key identity, and device metadata."""

    mode: EnrollmentMode = EnrollmentMode.NEW
    device: DeviceMetadata | None = None
    candidate_public_key: str | None = Field(
        default=None,
        max_length=128,
        validation_alias=AliasChoices("candidate_public_key", "public_key"),
    )
    key_id: str | None = Field(default=None, max_length=128)
    target_connector_id: str | None = Field(
        default=None,
        max_length=128,
        validation_alias=AliasChoices("target_connector_id", "connector_id"),
    )
    expected_realm_id: str | None = Field(default=None, max_length=128)


class EnrollmentProofRequest(BaseModel):
    """Proof that the client possesses the installation private key."""

    device_code: str = Field(min_length=32, max_length=128)
    signature: str = Field(min_length=86, max_length=128)


class DeviceMetadata(BaseModel):
    """Human-visible metadata for one logical device."""

    name: str = Field(min_length=1, max_length=128)
    description: str = Field(default="", max_length=1024)


class TokenExchangeRequest(BaseModel):
    """Tunnel enrollment token exchange request."""

    device_code: str = Field(min_length=32, max_length=128)
    wait_seconds: int = 25


class TunnelTokenResponse(BaseModel):
    """Authorized tunnel token exchange response."""

    status: Literal["authorization_pending", "authorized"]
    connector_id: str | None = None
    tunnel_id: str | None = None
    token_type: Literal["Bearer"] | None = None
    access_token: str | None = None
    realm_id: str | None = None


class TunnelMetadata(BaseModel):
    """Authenticated tunnel metadata response."""

    id: str
    connector_id: str
    status: TunnelStatus
    credential_generation: int = 0


class HealthResponse(BaseModel):
    """HTTP health response."""

    status: Literal["ok"]
    service: Literal["minsh_server"]
