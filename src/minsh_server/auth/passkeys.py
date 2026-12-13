"""One-use WebAuthn ceremonies bound to the operator link or admin session."""

from dataclasses import dataclass
import json
import secrets
from time import monotonic

from fastapi import HTTPException
from webauthn import (
    generate_authentication_options,
    generate_registration_options,
    options_to_json,
    verify_authentication_response,
    verify_registration_response,
)
from webauthn.helpers import base64url_to_bytes, bytes_to_base64url
from webauthn.helpers.structs import (
    AuthenticatorSelectionCriteria,
    PublicKeyCredentialDescriptor,
    ResidentKeyRequirement,
    UserVerificationRequirement,
)

from minsh_server.storage import _digest, _now
from .owner import OwnerStore, one, rows


@dataclass(frozen=True)
class Ceremony:
    action: str
    challenge: bytes
    deadline: float
    binding: str
    target: str


class Passkeys:
    def __init__(self, store: OwnerStore):
        self.store = store
        self.pending: dict[str, Ceremony] = {}

    async def begin(self, db, action, cookie, link="", target=""):
        owner = await one(db, "SELECT * FROM minsh_owner")
        binding = ""
        if action == "setup":
            if not self.store.valid_link(owner, link):
                raise HTTPException(403, "Link invalid or expired. Request a new link from the console.")
            binding = _digest(link)
        elif action == "login":
            if owner["state"] != "active":
                raise HTTPException(403, "Use the link from the server console.")
        elif action in ("add", "register-backup", "remove"):
            if not await self.store.session(db, cookie):
                raise HTTPException(401, "Please sign in again.")
            binding = _digest(cookie)
        else:
            raise HTTPException(400, "Invalid action.")

        now = monotonic()
        self.pending = {k: v for k, v in self.pending.items() if v.deadline > now}
        if len(self.pending) >= 256:
            raise HTTPException(429, "Too many requests. Try again later.")
        if action in ("setup", "register-backup"):
            registered = await rows(db, "SELECT id FROM passkeys")
            options = generate_registration_options(
                rp_id=self.store.rp_id,
                rp_name="MINSH",
                user_name="Owner",
                user_id=owner["handle"],
                authenticator_selection=AuthenticatorSelectionCriteria(
                    resident_key=ResidentKeyRequirement.REQUIRED,
                    require_resident_key=True,
                    user_verification=UserVerificationRequirement.REQUIRED,
                ),
                exclude_credentials=[
                    PublicKeyCredentialDescriptor(id=base64url_to_bytes(r[0])) for r in registered
                ],
            )
            kind = "create"
        else:
            options = generate_authentication_options(
                rp_id=self.store.rp_id,
                user_verification=UserVerificationRequirement.REQUIRED,
            )
            kind = "get"
        flow = secrets.token_urlsafe(24)
        self.pending[flow] = Ceremony(action, options.challenge, now + 120, binding, target)
        return {"flow": flow, "kind": kind, "options": json.loads(options_to_json(options))}

    async def finish(self, db, flow, cookie, credential, link):
        ceremony = self.pending.pop(flow, None)
        if ceremony is None or ceremony.deadline <= monotonic():
            raise HTTPException(403, "Passkey request expired.")
        owner = await one(db, "SELECT * FROM minsh_owner")
        action = ceremony.action
        if action == "setup":
            if ceremony.binding != _digest(link) or not self.store.valid_link(owner, link):
                raise HTTPException(403, "Link invalid or expired.")
        elif action != "login":
            if ceremony.binding != _digest(cookie) or not await self.store.session(db, cookie):
                raise HTTPException(401, "Please sign in again.")

        checks = dict(
            credential=credential,
            expected_challenge=ceremony.challenge,
            expected_rp_id=self.store.rp_id,
            expected_origin=self.store.origin,
            require_user_verification=True,
        )
        if action in ("setup", "register-backup"):
            try:
                result = verify_registration_response(**checks)
            except Exception:
                raise HTTPException(403, "Passkey registration failed.") from None
            key_id = bytes_to_base64url(result.credential_id)
            if await one(db, "SELECT 1 FROM passkeys WHERE id=?", (key_id,)):
                raise HTTPException(409, "Passkey already registered.")
            await db.execute(
                "INSERT INTO passkeys VALUES(?,?,?,?,?)",
                (
                    key_id,
                    result.credential_public_key,
                    result.sign_count,
                    ceremony.target or "Owner",
                    _now().isoformat(),
                ),
            )
            if action == "setup":
                await db.execute("UPDATE minsh_owner SET state='active',link=NULL,deadline=NULL")
        else:
            key_id = credential.get("id")
            if not isinstance(key_id, str) or owner["state"] != "active":
                raise HTTPException(403, "Passkey verification failed.")
            key = await one(db, "SELECT * FROM passkeys WHERE id=?", (key_id,))
            if key is None:
                raise HTTPException(403, "Passkey verification failed.")
            try:
                assertion = verify_authentication_response(
                    **checks,
                    credential_public_key=key["public_key"],
                    credential_current_sign_count=key["counter"],
                )
                if bytes_to_base64url(assertion.credential_id) != key_id or credential["response"][
                    "userHandle"
                ] != bytes_to_base64url(owner["handle"]):
                    raise ValueError
            except Exception:
                raise HTTPException(403, "Passkey verification failed.") from None
            await db.execute("UPDATE passkeys SET counter=? WHERE id=?", (assertion.new_sign_count, key_id))
            if action == "add":
                return await self.begin(db, "register-backup", cookie, target=ceremony.target), None
            if action == "remove":
                if (await one(db, "SELECT count(*) FROM passkeys"))[0] <= 1:
                    raise HTTPException(409, "Keep at least one passkey.")
                if not (await db.execute("DELETE FROM passkeys WHERE id=?", (ceremony.target,))).rowcount:
                    raise HTTPException(404, "Passkey not found.")
                await db.execute("DELETE FROM admin_sessions")
        return {"ok": True}, await self.store.new_session(db, cookie)
