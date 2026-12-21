"""Same-origin owner console, independent of MCP and tunnel credentials."""

import json
import re
from pathlib import Path

from fastapi import FastAPI, HTTPException, Request
from fastapi.responses import HTMLResponse, JSONResponse, RedirectResponse, Response

from minsh_server import __version__
from minsh_server.events import mount_events
from minsh_server.limits import EnrollmentRateLimiter
from minsh_server.storage import _digest, _now

from .owner import OwnerStore, one, rows
from .passkeys import Passkeys

HEADERS = {
    "Cache-Control": "no-store",
    "Referrer-Policy": "no-referrer",
    "X-Content-Type-Options": "nosniff",
    "Content-Security-Policy": "default-src 'none'; script-src 'self'; style-src 'self'; "
    "connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'",
}


async def payload(request, origin):
    # A custom header and exact Origin are mandatory, including for sign-in.
    if (
        request.headers.get("origin") != origin
        or request.headers.get("x-minsh") != "1"
        or request.headers.get("content-type") != "application/json"
    ):
        raise HTTPException(403, "Use the configured MINSH origin.")
    body = bytearray()
    async for chunk in request.stream():
        if len(body) + len(chunk) > 65536:
            raise HTTPException(413, "Request too large.")
        body.extend(chunk)
    try:
        data = json.loads(body)
        if isinstance(data, dict):
            return data
    except ValueError, RecursionError:
        pass
    raise HTTPException(400, "Invalid request.")


def field(data, name, limit=2048):
    value = data.get(name, "")
    if not isinstance(value, str) or len(value) > limit or not value.isprintable():
        raise HTTPException(400, "Invalid field.")
    return value.strip()


def label(data):
    value = field(data, "label", 80)
    if not value:
        raise HTTPException(400, "Enter a name.")
    return value


def encode_rules(rules):
    """Keep grants for discovered tools distinct from manually listed tools."""
    if not isinstance(rules, dict) or len(rules) > 256:
        raise HTTPException(400, "Invalid access rules.")
    canonical = {}
    for path, mode in rules.items():
        parts = path.split("/")
        if (
            not path.isprintable() or len(path.encode()) > 1024
            or "\\" in path or ":" in path
            or any(p in ("", ".", "..") for p in parts)
            or not isinstance(mode, str)
        ):
            raise HTTPException(400, "Invalid resource path.")
        if mode in ("x", "ask", "auto-x", "auto-ask", "auto-safe", "auto-unsafe"):
            if len(parts) != 3 or not parts[0].endswith(".mcp") or parts[1] != "bin":
                raise HTTPException(400, "Select a specific MCP tool.")
            canonical[path] = mode
            continue
        elif len(mode) != len(set(mode)) or not set(mode) <= set("lrsip"):
            raise HTTPException(400, "Invalid permissions.")
        canonical[path] = "".join(bit for bit in "lrsip" if bit in mode)
    return json.dumps(canonical, sort_keys=True, ensure_ascii=False, separators=(",", ":"))


def provider_grants(data, authorized, existing, router):
    """Only a live, reviewed identity may add trust. Offline revocation is valid."""
    previous = {row["connector_id"]: json.loads(row["trusted_mcp"]) for row in existing}
    selections = data.get("trusted_mcp", {})
    if not isinstance(selections, dict) or not selections.keys() <= authorized.keys():
        raise HTTPException(400, "Invalid MCP service selection.")
    result = {}
    for host in authorized:
        old = previous.get(host, {})
        pins = selections.get(host, old)
        if not isinstance(pins, dict) or len(pins) > 512:
            raise HTTPException(400, "Invalid MCP service selection.")
        if pins != old:
            channel = router.current(authorized[host]) if router else None
            live = channel.providers() if channel else {}
            for name, pin in pins.items():
                if not isinstance(pin, str) or not pin or (old.get(name) != pin and live.get(name) != pin):
                    raise HTTPException(400, "Refresh and review the current MCP service before trusting it.")
        result[host] = json.dumps(pins, sort_keys=True, separators=(",", ":"))
    return result


def mount_admin(
    app: FastAPI, owners: OwnerStore, devices, keys, waiter, limiter, invalidate, router=None
):
    ceremonies = Passkeys(owners)
    login_limit = EnrollmentRateLimiter()
    assets = Path(__file__).with_name("web")
    if router and router.journal:
        mount_events(app, router.journal, HEADERS)

    @app.get("/admin/events.js", include_in_schema=False)
    async def events_script():
        return Response(
            (assets / "events.js").read_text(), media_type="text/javascript", headers=HEADERS
        )

    @app.get("/device", include_in_schema=False)
    @app.get("/account/api-keys", include_in_schema=False)
    async def redirect(request: Request):
        section = "hosts" if request.url.path == "/device" else "keys"
        return RedirectResponse(f"/admin?section={section}", 303, headers=HEADERS)

    @app.get("/admin", include_in_schema=False)
    async def admin_page():
        return HTMLResponse((assets / "index.html").read_text(), headers=HEADERS)

    @app.get("/admin/app.js", include_in_schema=False)
    async def javascript():
        return Response(
            (assets / "app.js").read_text(),
            media_type="text/javascript",
            headers=HEADERS,
        )

    @app.get("/admin/style.css", include_in_schema=False)
    async def styles():
        return Response(
            (assets / "style.css").read_text(), media_type="text/css", headers=HEADERS
        )

    @app.get("/admin/console.js", include_in_schema=False)
    async def console_script():
        return Response(
            (assets / "console.js").read_text(), media_type="text/javascript", headers=HEADERS
        )

    @app.get("/admin/state", include_in_schema=False)
    async def state(request: Request):
        async with owners.transaction(write=False) as db:
            session = await owners.session(db, request.cookies.get(owners.cookie, ""))
            if not session:
                mode = (await one(db, "SELECT state FROM minsh_owner"))[0]
                return JSONResponse(
                    {"mode": "login" if mode == "active" else "locked"}, headers=HEADERS
                )
            principal = session[0]
            hosts = await rows(
                db,
                """SELECT connector_id AS id, device_name AS name, alias, device_description AS description,
                                  tunnel_id, credential_generation, status, runtime_status AS runtime FROM connectors JOIN tunnels USING(connector_id)
                                  LEFT JOIN minsh_aliases USING(connector_id)
                                  WHERE owner_principal_id=? ORDER BY device_name""",
                (principal,),
            )
            passkeys = await rows(
                db, "SELECT id, label, created FROM passkeys ORDER BY created"
            )
            api_keys = await rows(
                db,
                """SELECT key_id AS id,label,created_at AS created,last_used_at AS used
                                      FROM minsh_auth_keys WHERE principal_id=? AND revoked_at IS NULL
                                      ORDER BY created_at DESC""",
                (principal,),
            )
            grants = await rows(
                db,
                """SELECT key_id, connector_id, rules, trust_forms, trusted_mcp FROM minsh_host_grants
                JOIN minsh_auth_keys USING(key_id) WHERE principal_id=? AND revoked_at IS NULL""",
                (principal,),
            )
            # Use one UTC boundary for all seven buckets, including quiet days.
            today = (await one(db, "SELECT date('now')"))[0]
            usage = await rows(
                db,
                """SELECT day,connector_id,outcome,calls FROM minsh_counts
                JOIN connectors USING(connector_id) WHERE owner_principal_id=?
                AND day BETWEEN date(?,'-6 days') AND ?""",
                (principal, today, today),
            )
            totals = {}
            daily = {}
            for entry in usage:
                for counts in (totals.setdefault(entry["connector_id"], {}),
                               daily.setdefault(entry["day"], {})):
                    outcome = entry["outcome"]
                    counts[outcome] = counts.get(outcome, 0) + entry["calls"]
            services = await rows(
                db,
                """SELECT connector_id,service,outcome,SUM(calls) AS calls FROM minsh_service_counts
                JOIN connectors USING(connector_id) WHERE owner_principal_id=?
                AND day BETWEEN date(?,'-6 days') AND ?
                GROUP BY connector_id,service,outcome""", (principal, today, today),
            )
            history = await rows(
                db, """SELECT created,action,target,host FROM minsh_access_history
                WHERE principal=? ORDER BY rowid DESC LIMIT 50""", (principal,),
            )

            def host_state(host):
                channel = router.current(host) if router and host["status"] == "ACTIVE" else None
                info = dict(host)
                del info["tunnel_id"], info["credential_generation"]
                info["inventory"] = channel.inventory if channel else None
                info["online"] = channel is not None
                info["client"] = channel.update.snapshot() if channel else None
                info["scoped"] = bool(channel and channel.permissions)
                info["tool_modes"] = bool(channel and channel.permissions == 2)
                info["elicitation"] = bool(channel and channel.elicitation)
                info["services"] = [dict(s) for s in services if s["connector_id"] == host["id"]]
                return info

            return JSONResponse(
                {
                    "mode": "admin",
                    "history": list(map(dict, history)),
                    "endpoint": owners.origin + "/mcp",
                    "version": __version__,
                    "today": today,
                    "daily": daily,
                    "monitor": await router.journal.summary(db, principal, today)
                    if router and router.journal else None,
                    "hosts": [
                        dict(
                            host_state(h),
                            usage=totals.get(h["id"], {}),
                        )
                        for h in hosts
                    ],
                    "passkeys": list(map(dict, passkeys)),
                    "keys": [
                        dict(
                            k,
                            trusted_mcp={
                                g["connector_id"]: json.loads(g["trusted_mcp"])
                                for g in grants
                                if g["key_id"] == k["id"] and g["trusted_mcp"] != "{}"
                            },
                            trusted_hosts=[
                                g["connector_id"] for g in grants
                                if g["key_id"] == k["id"] and g["trust_forms"] == 1
                            ],
                            rules={
                                g["connector_id"]: json.loads(g["rules"])
                                for g in grants
                                if g["key_id"] == k["id"] and g["rules"] is not None
                            },
                            hosts=[
                                g["connector_id"]
                                for g in grants
                                if g["key_id"] == k["id"]
                            ],
                        )
                        for k in api_keys
                    ],
                },
                headers=HEADERS,
            )

    @app.post("/admin/{action}", include_in_schema=False)
    async def change(action: str, request: Request):
        data = await payload(request, owners.origin)
        cookie = request.cookies.get(owners.cookie, "")
        link = field(data, "link")
        target = field(data, "id")
        if action == "begin":
            purpose = field(data, "purpose")
            if purpose == "login" and not login_limit.allow_enrollment(
                request.client.host if request.client else "unknown"
            ):
                raise HTTPException(429, "Too many attempts. Try again later.")
            if purpose not in ("login", "setup", "add", "remove"):
                raise HTTPException(400, "Invalid action.")
            if purpose in ("setup", "add"):
                target = label(data)
            async with owners.transaction(write=False) as db:
                options = await ceremonies.begin(db, purpose, cookie, link, target)
            return JSONResponse(options, headers=HEADERS)
        if action == "finish":
            credential = data.get("credential")
            if not isinstance(credential, dict):
                raise HTTPException(400, "Missing credential.")
            async with owners.transaction() as db:
                output, raw = await ceremonies.finish(
                    db, field(data, "flow"), cookie, credential, link
                )
            response = JSONResponse(output, headers=HEADERS)
            if raw:
                response.set_cookie(
                    owners.cookie,
                    raw,
                    max_age=43200,
                    secure=owners.secure,
                    httponly=True,
                    samesite="strict",
                    path="/",
                )
            return response

        if action in ("client-status", "check-client", "update-client"):
            requested = field(data, "version", 32) if action == "update-client" else ""
            if action == "update-client" and not requested:
                raise HTTPException(400, "Select a client version.")
            async with owners.transaction(write=False) as db:
                session = await owners.session(db, cookie)
                if not session:
                    raise HTTPException(401, "Please sign in again.")
                host = await one(
                    db,
                    """SELECT tunnel_id, credential_generation FROM connectors
                    JOIN tunnels USING(connector_id)
                    WHERE connector_id=? AND owner_principal_id=? AND status='ACTIVE'""",
                    (target, session[0]),
                )
                if not host:
                    raise HTTPException(404, "Active host not found.")
            channel = router.current(host) if router else None
            if action == "client-status":
                return JSONResponse(channel.update.snapshot() if channel else
                                    {"status": "offline"}, headers=HEADERS)
            if not channel:
                raise HTTPException(409, "Host offline. Reconnect and try again.")
            await channel.update.request(channel, requested)
            if requested:
                async with owners.transaction() as db:
                    await db.execute(
                        "INSERT INTO minsh_access_history VALUES(?,?,?,?,?)",
                        (session[0], _now().isoformat(), "client-update-requested", target, requested),
                    )
                    await db.execute("""DELETE FROM minsh_access_history WHERE rowid NOT IN
                        (SELECT rowid FROM minsh_access_history ORDER BY rowid DESC LIMIT 500)""")
            return JSONResponse(channel.update.snapshot(), headers=HEADERS)

        output = {"ok": True}
        async with owners.transaction() as db:
            session = await owners.session(db, cookie)
            if not session:
                raise HTTPException(401, "Please sign in again.")
            principal = session[0]
            events = []
            if action == "logout":
                await db.execute(
                    "DELETE FROM admin_sessions WHERE digest=?", (_digest(cookie),)
                )
            elif action in ("create-key", "grant-hosts"):
                selected = data.get("hosts", [])
                if not isinstance(selected, list) or not all(
                    isinstance(item, str) for item in selected
                ):
                    raise HTTPException(400, "Invalid host selection.")
                limits = data.get("rules", {})
                if not isinstance(limits, dict) or not set(limits) <= set(selected):
                    raise HTTPException(400, "Invalid rule assignment.")
                limits = {host: encode_rules(value) for host, value in limits.items()}
                # Only an explicit selection can replace a restricted grant with NULL.
                full = data.get("full_access", [])
                if (
                    not isinstance(full, list)
                    or not all(isinstance(host, str) for host in full)
                    or len(set(full)) != len(full)
                    or not set(full) <= set(selected) - set(limits)
                    or ("full_access" in data and "rules" not in data)
                ):
                    raise HTTPException(400, "Invalid full access selection.")
                limits.update(dict.fromkeys(full))
                trusted = data.get("trusted_hosts", [])
                if (not isinstance(trusted, list)
                        or not all(isinstance(h, str) for h in trusted)
                        or not set(trusted) <= set(selected)):
                    raise HTTPException(400, "Invalid confirmation settings.")
                if action == "create-key":
                    key, raw = await keys.create_in(db, principal, label(data))
                    target = key.key_id
                    output = {"key": raw}
                    events.append(("create-key", ""))
                elif not await one(
                    db,
                    "SELECT 1 FROM minsh_auth_keys WHERE key_id=? AND principal_id=? AND revoked_at IS NULL",
                    (target, principal),
                ):
                    raise HTTPException(404, "Key not found.")
                authorized = await rows(
                    db,
                    """SELECT connector_id,tunnel_id,credential_generation FROM connectors JOIN tunnels USING(connector_id)
                    WHERE owner_principal_id=? AND status='ACTIVE'""",
                    (principal,),
                )
                if not set(selected).issubset({r["connector_id"] for r in authorized}):
                    raise HTTPException(400, "Unknown or revoked host.")
                existing = await rows(
                    db,
                    "SELECT connector_id,rules,trust_forms,trusted_mcp FROM minsh_host_grants WHERE key_id=?",
                    (target,),
                )
                previous = {r["connector_id"] for r in existing}
                providers = provider_grants(data, {
                    r["connector_id"]: r for r in authorized if r["connector_id"] in selected
                }, existing, router)
                # Old console versions omit the entire map. The resource editor
                # must never silently turn a missing rule into a new broad grant.
                if "rules" in data and set(selected) - previous - set(limits):
                    raise HTTPException(400, "Refresh and choose permissions for every new host.")
                for row in existing:
                    host = row["connector_id"]
                    if host not in selected:
                        continue
                    rules = limits.get(host, row["rules"])
                    trust = host in trusted if "trusted_hosts" in data else row["trust_forms"]
                    if rules != row["rules"]:
                        events.append(("grant-full-access" if rules is None else "change-rules", host))
                    if trust != row["trust_forms"]:
                        events.append(("trust-forms" if trust else "disable-forms", host))
                    pin_changed = providers[host] != row["trusted_mcp"]
                    if pin_changed:
                        events.append(("change-mcp-trust", host))
                    if rules != row["rules"] or trust != row["trust_forms"] or pin_changed:
                        await db.execute(
                            """UPDATE minsh_host_grants SET rules=?,trust_forms=?,trusted_mcp=?,grant_id=hex(randomblob(16))
                               WHERE key_id=? AND connector_id=?""",
                            (rules, trust, providers[host], target, host),
                        )
                for host in previous - set(selected):
                    events.append(("remove-access", host))
                    await db.execute(
                        "DELETE FROM minsh_host_grants WHERE key_id=? AND connector_id=?",
                        (target, host),
                    )
                for host in set(selected) - previous:
                    events.append(("grant-rules" if limits.get(host) is not None else "grant-host", host))
                    if host in trusted:
                        events.append(("trust-forms", host))
                    if providers[host] != "{}":
                        events.append(("change-mcp-trust", host))
                    await db.execute(
                        """INSERT INTO minsh_host_grants(key_id,connector_id,grant_id,rules,trust_forms,trusted_mcp)
                        VALUES(?,?,hex(randomblob(16)),?,?,?)""",
                        (target, host, limits.get(host), host in trusted, providers[host]),
                    )
            elif action == "revoke-key":
                if not await keys.revoke_in(db, principal, target):
                    raise HTTPException(404, "Key not found.")
            elif action == "revoke-host":
                revoked = await owners.revoke_hosts(db, principal, target)
                if not revoked:
                    raise HTTPException(404, "Host not found.")
            elif action == "delete-host":
                if not await owners.delete_revoked_host(db, principal, target):
                    raise HTTPException(404, "Revoked host not found. Refresh the host list.")
            elif action in ("preview", "approve"):
                source = request.client.host if request.client else "unknown"
                if not limiter.allow_user_code(
                    source
                ) or not limiter.allow_user_code_principal(principal):
                    raise HTTPException(429, "Too many attempts. Try again later.")
                code = field(data, "code", 9).replace("-", "")
                if not re.fullmatch("[0-9]{8}", code):
                    raise HTTPException(400, "Invalid or expired code.")
                if action == "preview":
                    pending = await one(
                        db,
                        """SELECT e.enrollment_id AS id, COALESCE(c.device_name, e.device_name) AS name,
                        COALESCE(c.device_description, e.device_description) AS description, e.mode
                        FROM enrollments e LEFT JOIN connectors c ON e.target_connector_id=c.connector_id
                        WHERE e.user_code_digest=? AND e.status='PENDING_AUTH' AND e.expires_at>?
                        AND (e.mode='NEW' OR c.owner_principal_id=?)""",
                        (_digest(code), _now().isoformat(), principal),
                    )
                    if pending is None:
                        raise HTTPException(400, "Invalid or expired code.")
                    output = dict(pending)
                else:
                    approved = await devices.authorize_in(db, code, principal, target)
                    if approved is None:
                        raise HTTPException(400, "Invalid or expired code.")
            else:
                raise HTTPException(404, "Unknown operation.")
            if action in ("revoke-key", "revoke-host", "delete-host"):
                events.append((action, ""))
            if events:
                await db.executemany(
                    "INSERT INTO minsh_access_history VALUES(?,?,?,?,?)",
                    [(principal, _now().isoformat(), event, target, host) for event, host in events],
                )
                await db.execute("""DELETE FROM minsh_access_history WHERE rowid NOT IN
                    (SELECT rowid FROM minsh_access_history ORDER BY rowid DESC LIMIT 500)""")
        if action == "approve":
            await waiter.notify(approved.enrollment_id)
        if action == "revoke-host":
            for tunnel, generation, _ in revoked:
                await invalidate(tunnel, generation)
                await owners.acknowledge(tunnel, generation)
        response = JSONResponse(output, headers=HEADERS)
        if action == "logout":
            response.delete_cookie(
                owners.cookie, secure=owners.secure, httponly=True, samesite="strict"
            )
        return response
