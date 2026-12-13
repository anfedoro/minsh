"""Ed25519 enrollment proof and canonical transcript helpers."""

import base64
from hashlib import sha256
import json

from cryptography.exceptions import InvalidSignature
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey


TRANSCRIPT_VERSION = "mcp-mux-enrollment-v1"


def encode_bytes(value: bytes) -> str:
    """Encode binary protocol fields as unpadded base64url."""
    return base64.urlsafe_b64encode(value).rstrip(b"=").decode("ascii")


def decode_bytes(value: str, *, expected_length: int) -> bytes | None:
    """Decode one strict unpadded base64url protocol field."""
    if not value or any(character not in "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_" for character in value):
        return None
    try:
        decoded = base64.urlsafe_b64decode(value + "=" * (-len(value) % 4))
    except ValueError:
        return None
    return decoded if len(decoded) == expected_length else None


def key_id_for_public_key(public_key: bytes) -> str:
    """Derive an opaque stable key identifier from public key bytes."""
    return f"ed25519_{sha256(public_key).hexdigest()}"


def canonical_enrollment_transcript(
    *,
    enrollment_id: str,
    challenge: str,
    mode: str,
    key_id: str,
    audience: str,
    connector_id: str | None = None,
) -> bytes:
    """Serialize the versioned enrollment proof transcript deterministically."""
    payload = {
        "audience": audience,
        "challenge": challenge,
        "connector_id": connector_id,
        "enrollment_id": enrollment_id,
        "key_id": key_id,
        "mode": mode,
        "protocol_version": TRANSCRIPT_VERSION,
    }
    return json.dumps(
        payload,
        ensure_ascii=True,
        separators=(",", ":"),
        sort_keys=True,
    ).encode("utf-8")


def verify_signature(public_key: bytes, signature: bytes, transcript: bytes) -> bool:
    """Verify one Ed25519 signature without exposing key material in errors."""
    try:
        Ed25519PublicKey.from_public_bytes(public_key).verify(signature, transcript)
    except (InvalidSignature, ValueError):
        return False
    return True
