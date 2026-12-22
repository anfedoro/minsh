"""Validate host permissions for both saved keys and transient test runs."""

import json

from fastapi import HTTPException


def encode_rules(rules):
    """Keep grants for discovered tools distinct from manually listed tools."""
    if not isinstance(rules, dict) or len(rules) > 256:
        raise HTTPException(400, "Invalid access rules.")
    canonical = {}
    for path, mode in rules.items():
        parts = path.split("/")
        if (
            not path.isprintable()
            or len(path.encode()) > 1024
            or "\\" in path
            or ":" in path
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
    return json.dumps(
        canonical, sort_keys=True, ensure_ascii=False, separators=(",", ":")
    )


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
                if (
                    not isinstance(pin, str)
                    or not pin
                    or (old.get(name) != pin and live.get(name) != pin)
                ):
                    raise HTTPException(
                        400,
                        "Refresh and review the current MCP service before trusting it.",
                    )
        result[host] = json.dumps(pins, sort_keys=True, separators=(",", ":"))
    return result


def parse_access(data):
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
    if (
        not isinstance(trusted, list)
        or not all(isinstance(h, str) for h in trusted)
        or not set(trusted) <= set(selected)
    ):
        raise HTTPException(400, "Invalid confirmation settings.")
    return selected, limits, trusted
