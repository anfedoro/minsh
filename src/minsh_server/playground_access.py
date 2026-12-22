"""Describe the reviewed scope without granting or probing any resource."""

import json

BITS = {"l": "list", "r": "read", "s": "search", "i": "image", "p": "pdf"}
NOT_SELECTED = "Host not selected in Playground Test access"
NOT_PERMITTED = "Resource not permitted by Playground Test access"
HOST_POLICY = "Operation denied by host policy"
INVALID = "Invalid command or host path"


def nearest(rules, path, fallback=""):
    while path:
        if path in rules:
            return rules[path]
        path = path.rpartition("/")[0]
    return fallback


def tool_mode(item, rules, pins):
    path = item["path"]
    mode = rules.get(path) if rules is not None else "x"
    if item.get("discovery") == "auto":
        if rules is None or mode in ("auto-safe", "auto-unsafe"):
            risk = item.get("risk")
            if (
                path.split("/")[0] not in pins
                or rules is not None
                and mode != "auto-" + str(risk)
            ):
                return None
            return {"safe": "x", "unsafe": "ask"}.get(risk)
        return {"auto-x": "x", "auto-ask": "ask"}.get(mode)
    return mode if mode in ("x", "ask") else None


class Access:
    def __init__(self, alias, channel, rules, pins, forms):
        self.alias, self.channel = alias, channel
        self.inventory = channel.inventory if channel else None
        self.rules = json.loads(rules) if rules is not None else None
        self.pins = json.loads(pins)
        self.forms = bool(forms and channel and channel.elicitation)
        self.grant = {"rules": rules, "trusted_mcp": pins, "trust_forms": int(forms)}
        self.items = {r["path"]: r for r in (self.inventory or {}).get("resources", [])}
        self.local = {
            p: r["mode"] for p, r in self.items.items() if r["kind"] == "rule"
        }

    def snapshot(self):
        resources = []
        for path, item in self.items.items():
            if item["kind"] == "filesystem":
                paths = {path}
                paths.update(p for p in self.rules or {} if p.startswith(path + "/"))
                paths.update(p for p in self.local if p.startswith(path + "/"))
                for target in sorted(paths):
                    allowed = (
                        nearest(self.rules, target) if self.rules is not None else BITS
                    )
                    if not allowed and target not in (self.rules or {}):
                        continue
                    local = nearest(self.local, target, item["mode"])
                    operations = [
                        name
                        for bit, name in BITS.items()
                        if bit in allowed and bit in item["mode"] and bit in local
                    ]
                    resources.append({"path": target, "operations": operations})
            elif item["kind"] == "tool" and item.get("available") is not False:
                mode = tool_mode(item, self.rules, self.pins)
                local = item.get("local_mode")
                if not mode or local not in ("allow", "ask"):
                    continue
                ask = mode == "ask" or local == "ask"
                if not ask or self.forms:
                    resources.append(
                        {"path": path, "operations": ["ask" if ask else "execute"]}
                    )
        return {
            "host": self.alias,
            "mode": "default" if self.rules is None else "custom",
            "confirmations": self.forms,
            "resources": resources,
            "inventory_complete": bool(
                self.inventory and not self.inventory.get("truncated")
            ),
        }

    def refusal(self, path, action):
        # A missing file and a hidden object share one client error. Only refine
        # it when a reviewed rule independently excludes the operation.
        root = path.split("/")[0]
        if not root or root in ("AGENTS.md", "proc"):
            return None
        if self.rules is not None and not any(
            p.split("/")[0] == root and mode for p, mode in self.rules.items()
        ):
            return NOT_PERMITTED
        item = self.items.get(root, {})
        if item.get("kind") == "filesystem":
            bit = {"ls": "l", "tree": "l", "find": "l", "grep": "s"}.get(action, "r")
            if action == "cat":
                if path.lower().endswith(".pdf"):
                    bit = "p"
                elif path.lower().endswith((".jpg", ".jpeg", ".png")):
                    bit = "i"
            elif action not in (
                "ls",
                "tree",
                "find",
                "grep",
                "head",
                "tail",
                "sed",
                "wc",
            ):
                return None
            if self.rules is not None and bit not in nearest(self.rules, path):
                if bit == "l" and any(
                    p.startswith(path + "/") and m for p, m in self.rules.items()
                ):
                    return None
                return NOT_PERMITTED
            if bit not in item["mode"] or bit not in nearest(
                self.local, path, item["mode"]
            ):
                return HOST_POLICY
        if action in ("tool", "cat") and path.startswith(root + "/bin/"):
            tool = self.items.get(path)
            if self.rules is not None and path not in self.rules:
                return NOT_PERMITTED
            if tool and tool.get("kind") == "tool":
                if not tool_mode(tool, self.rules, self.pins):
                    return NOT_PERMITTED
                if tool.get("local_mode") == "deny":
                    return HOST_POLICY
        return None
