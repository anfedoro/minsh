"""Helpers for exercising the installation-key enrollment protocol."""

from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey
from cryptography.hazmat.primitives.serialization import Encoding, PublicFormat

from minsh_server.device_crypto import (
    canonical_enrollment_transcript,
    encode_bytes,
    key_id_for_public_key,
)
from minsh_server.models import DeviceMetadata, EnrollmentMode, EnrollmentSecrets
from minsh_server.storage import DeviceStore


def new_key() -> tuple[Ed25519PrivateKey, str, str]:
    """Create a client key and its wire public key/key id."""
    private_key = Ed25519PrivateKey.generate()
    public_key = private_key.public_key().public_bytes(Encoding.Raw, PublicFormat.Raw)
    return private_key, encode_bytes(public_key), key_id_for_public_key(public_key)


async def create_new_enrollment(
    store: DeviceStore,
    *,
    device: DeviceMetadata | None = None,
) -> tuple[EnrollmentSecrets, Ed25519PrivateKey]:
    """Create and prove one NEW enrollment at the storage boundary."""
    private_key, public_key, key_id = new_key()
    enrollment = await store.create_enrollment(
        mode=EnrollmentMode.NEW,
        candidate_public_key=public_key,
        key_id=key_id,
        device=device,
    )
    transcript = canonical_enrollment_transcript(
        enrollment_id=enrollment.enrollment_id,
        challenge=enrollment.challenge,
        mode=EnrollmentMode.NEW.value,
        key_id=enrollment.key_id,
        audience=store.public_base_url,
    )
    proof = await store.verify_enrollment_proof(
        enrollment.device_code,
        encode_bytes(private_key.sign(transcript)),
    )
    assert proof is not None
    return proof, private_key
