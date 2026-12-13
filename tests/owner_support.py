"""Small test authenticator using a real ES256 credential and none attestation."""

import json
from hashlib import sha256
from secrets import token_bytes

import cbor2
from cryptography.hazmat.primitives import hashes
from cryptography.hazmat.primitives.asymmetric import ec
from webauthn.helpers import bytes_to_base64url as encode

from minsh_server.auth.owner import OwnerStore

ORIGIN = "http://localhost:3600"
HEADERS = {"Origin": ORIGIN, "X-Minsh": "1"}


class Authenticator:
    def __init__(self):
        self.private = ec.generate_private_key(ec.SECP256R1())
        self.id = token_bytes(32)
        self.count = 0

    def sign(self, options, origin=ORIGIN, flags=5):
        creating = "user" in options
        rp = options["rp"]["id"] if creating else options["rpId"]
        client = json.dumps(
            {
                "type": "webauthn.create" if creating else "webauthn.get",
                "challenge": options["challenge"],
                "origin": origin,
            }
        ).encode()
        response = {"clientDataJSON": encode(client)}
        self.count += 1
        data = (
            sha256(rp.encode()).digest() + bytes([flags | (64 if creating else 0)]) + self.count.to_bytes(4)
        )
        if creating:
            self.handle = options["user"]["id"]
            point = self.private.public_key().public_numbers()
            key = cbor2.dumps({1: 2, 3: -7, -1: 1, -2: point.x.to_bytes(32), -3: point.y.to_bytes(32)})
            data += bytes(16) + len(self.id).to_bytes(2) + self.id + key
            response["attestationObject"] = encode(
                cbor2.dumps({"fmt": "none", "attStmt": {}, "authData": data})
            )
        else:
            signature = self.private.sign(data + sha256(client).digest(), ec.ECDSA(hashes.SHA256()))
            response.update(
                signature=encode(signature), authenticatorData=encode(data), userHandle=self.handle
            )
        return {"id": encode(self.id), "rawId": encode(self.id), "type": "public-key", "response": response}


async def post(client, action, **data):
    return await client.post("/admin/" + action, json=data, headers=HEADERS)


async def finish(client, auth, flow, link="", **kwargs):
    return await post(
        client, "finish", flow=flow["flow"], link=link, credential=auth.sign(flow["options"], **kwargs)
    )


async def setup(client, path):
    store = OwnerStore(path, ORIGIN)
    url, phrase = await store.bootstrap()
    link = url.split("#")[1]
    auth = Authenticator()
    auth.phrase = phrase
    begin = await post(client, "begin", purpose="setup", link=link, label="Main")
    result = await finish(client, auth, begin.json(), link=link)
    assert result.status_code == 200, result.text
    return auth


async def approve(client, code):
    preview = await post(client, "preview", code=code)
    assert preview.status_code == 200, preview.text
    result = await post(client, "approve", id=preview.json()["id"], code=code)
    assert result.status_code == 200, result.text
