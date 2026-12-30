"""Closed labels for the owner's shell counters. No command text or payloads."""

from collections import Counter, OrderedDict
from hashlib import sha256
from string import hexdigits
from time import monotonic
from typing import NamedTuple

from .auth.owner import rows

VERBS = frozenset(["ls", "tree", "grep", "cat", "find", "kill", "diff", "sed", "head", "tail", "wc", "help", "echo"])
# A model ID can contain arbitrary local paths, private aliases or credentials.
# Only explicitly known public labels may become dimensions.
MODELS = {name.casefold(): name for name in (
    "Muse-Glimmer-1.5-30B", "Qwen4-35B-A3B", "Qwen3.8-27B", "Qwen3.6-27B", "Qwen3.5-27B",
    "gpt-oss-20b", "gpt-oss-120b", "gpt-5", "gpt-5-mini", "gpt-5-nano",
)}
EFFORTS = frozenset(["none", "minimal", "low", "medium", "high", "xhigh", "max"])
ERROR_ID = "minsh.dev/errorId"
CORRECTS = "minsh.dev/corrects"


def command_name(word):
    if word.startswith("/"):
        return "tool"
    return word if word in VERBS else "unknown"


def model_labels(model, effort):
    return MODELS.get(model.casefold(), "unknown"), effort if effort in EFFORTS else "unknown"


class Sample(NamedTuple):
    day: str
    source: str
    verb: str
    model: str
    effort: str
    category: str
    construct: str
    stage: str


# An old client, or a provider without a more specific signal, stays ambiguous.
CLIENT_PROBLEMS = {
    "arguments": ("arguments", "arguments"),
    "regexp": ("arguments", "regexp"),
    "glob": ("arguments", "glob"),
    "grep_filter": ("arguments", "grep_filter"),
    "incomplete_search": ("incomplete", "search"),
    "pipeline": ("arguments", "pipeline"),
    "unavailable": ("unavailable_or_denied", "unknown"),
    "policy_changed": ("access_changed", "unknown"),
    "limit": ("limit", "unknown"),
    "provider": ("execution", "unknown"),
    "unknown_outcome": ("unknown", "unknown"),
}


def operation_stage(event, outcome):
    if outcome in ("timeout", "interrupted", "invalid_cache"):
        return "transport"
    if outcome == "denied" and not event.get("reason"):
        return "router"
    if event["returned"]:
        return "client"
    if event["sent"]:
        return "transport"
    if outcome == "invalid_command":
        return "validation"
    return "local" if event.get("local") else "router"


def sample(day, event, outcome, context, run):
    model, effort = getattr(run, "shell_labels", ("unknown", "unknown"))
    action = event.get("action")
    verb = action if action == "tool" or action in VERBS else "unknown"
    construct = "unknown"
    stage = operation_stage(event, outcome)
    if outcome == "invalid_command":
        category, construct = context.get("problem", ("arguments", "unknown"))
    elif outcome == "host_error" and event.get("approval") == "declined":
        category, construct = "access", "approval_declined"
    elif outcome == "host_error":
        issue = context.get("client_issue")
        category, construct = CLIENT_PROBLEMS.get(issue, ("execution", "unknown"))
        if issue in ("provider", "unknown_outcome"):
            stage = "provider"
    elif outcome == "denied":
        category = "access"
    elif outcome in ("timeout", "interrupted", "invalid_cache"):
        category = "transport"
    elif outcome == "output_limit":
        category, stage = "limit", "local"
    elif outcome in ("success", "offline", "busy", "cancelled", "internal_error"):
        category = outcome
    else:
        category = "unknown"
    return Sample(day, "playground" if run else "mcp", verb, model, effort, category, construct, stage)


class Corrections:
    """One-use cross-call references. No correlation by time, verb or proximity alone."""

    def __init__(self):
        self.pending = OrderedDict()

    def link(self, key, item, outcome, result, corrects, request_id):
        now = monotonic()
        while self.pending and next(iter(self.pending.values()))[0] <= now:
            self.pending.popitem(last=False)

        # Only the issuing key can refer to this error. Keep no caller IDs in
        # the aggregate, and let disconnects or a restart leave it unknown.
        def reference(value):
            return sha256(f"{key}:{value}".encode()).digest()

        update = None
        if isinstance(corrects, str) and len(corrects) == 32 and all(c in hexdigits for c in corrects):
            token = reference(corrects)
            previous = self.pending.get(token)
            if previous and previous[1].verb == item.verb:
                self.pending.pop(token)
                if outcome in ("success", "invalid_command", "denied", "offline", "busy", "host_error") and item.category != "unknown":
                    update = (previous[1], outcome == "success")
        if outcome == "invalid_command" and result is not None and item.verb != "unknown":
            if len(self.pending) >= 1024:
                self.pending.popitem(last=False)
            self.pending[reference(request_id)] = (now + 300, item)
            result.meta = {**(result.meta or {}), ERROR_ID: request_id}
        return update


async def initialize(db):
    await db.execute("""CREATE TABLE IF NOT EXISTS minsh_shell_daily (
        day TEXT NOT NULL, source TEXT NOT NULL, verb TEXT NOT NULL,
        model TEXT NOT NULL, effort TEXT NOT NULL, category TEXT NOT NULL,
        construct TEXT NOT NULL, stage TEXT NOT NULL, calls INTEGER NOT NULL,
        corrected INTEGER NOT NULL DEFAULT 0, failed INTEGER NOT NULL DEFAULT 0,
        PRIMARY KEY(day, source, verb, model, effort, category, construct, stage)
    ) WITHOUT ROWID""")


async def store(db, batch):
    if not batch:
        return
    counts = Counter(item for item, _ in batch)
    await db.executemany("""INSERT INTO minsh_shell_daily
        (day,source,verb,model,effort,category,construct,stage,calls)
        VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT DO UPDATE SET calls=calls+excluded.calls""",
        [(*item, n) for item, n in counts.items()])
    updates = []
    for _, link in batch:
        if link:
            old, ok = link
            updates.append((int(ok), int(not ok), *old))
    if updates:
        await db.executemany("""UPDATE minsh_shell_daily SET corrected=corrected+?, failed=failed+?
            WHERE day=? AND source=? AND verb=? AND model=? AND effort=? AND category=?
              AND construct=? AND stage=? AND corrected+failed<calls""", updates)


async def read(db, day):
    data = await rows(db, """SELECT source,verb,model,effort,category,construct,stage,
        sum(calls) AS calls, sum(corrected) AS corrected, sum(failed) AS failed
        FROM minsh_shell_daily WHERE day BETWEEN date('now','-6 days') AND date('now')
        AND (?='' OR day=?) GROUP BY source,verb,model,effort,category,construct,stage
        ORDER BY calls DESC, source,verb,model,effort,category,construct,stage""", (day, day))
    def dimension(row):
        return row["source"], row["verb"], row["model"], row["effort"]

    totals = Counter()
    groups = []
    for row in data:
        totals[dimension(row)] += row["calls"]
    for row in data:
        if row["category"] == "success":
            continue
        groups.append(dict(row, total=totals[dimension(row)],
                           unknown=row["calls"] - row["corrected"] - row["failed"]))
    return {"day": day, "groups": groups,
            "totals": {source: sum(n for k, n in totals.items() if k[0] == source)
                       for source in ("mcp", "playground")}}
