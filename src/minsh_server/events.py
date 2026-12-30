"""Bounded owner telemetry. No request strings, headers or response bodies."""

import asyncio
import json
import logging
import secrets
from collections import Counter
from contextlib import asynccontextmanager
from datetime import datetime, timezone

from fastapi import HTTPException, Request
from fastapi.responses import JSONResponse, StreamingResponse

from . import shell_stats
from .auth.owner import one, rows
from .diagnostics import Diagnostics

LOG = logging.getLogger(__name__)
MAX_ROWS = 5000
BATCH = 128


def utc():
    return datetime.now(timezone.utc).isoformat(timespec="milliseconds")


class Journal:
    """One writer for the single server process. Slow browsers never block routing."""

    def __init__(self, owners):
        self.owners = owners
        self.diagnostics = Diagnostics()
        self.corrections = shell_stats.Corrections()
        self.pending = asyncio.Queue(1024)
        self.listeners = {}
        self.failed = Counter()
        self.gaps = False
        self.wake = asyncio.Event()

    def reject(self):
        # The installation has a single owner. Never retain a rejected key or guess its identity.
        self.failed[utc()[:13]] += 1
        self.wake.set()

    def connection(self, host, reason):
        self.enqueue({"kind": "connection", "time": utc(), "host": host,
                      "reason": reason, "id": secrets.token_hex(16)})

    def enqueue(self, row):
        if self.pending.full():
            self.gaps = True
            return
        self.pending.put_nowait(row)
        self.wake.set()

    def publish(self, principal, event, stage, *, shell=None):
        frame = {**event, "stage": stage, "time": utc()}
        for queue, owner in self.listeners.items():
            if owner != principal:
                continue
            if queue.full():
                while not queue.empty():
                    queue.get_nowait()
                queue.put_nowait({"stage": "gap"})
            queue.put_nowait(frame)
        if stage == "finished":
            self.enqueue({**frame, "principal": principal, "kind": frame.get("kind", "call"),
                          "_shell": shell})

    def record_shell(self, principal, event, outcome, context, run, result, corrects):
        item = shell_stats.sample(utc()[:10], event, outcome, context, run)
        if run:
            # Test calls count only in their own aggregates, never in the
            # external client history, live stream or Overview.
            self.enqueue({"kind": "shell", "principal": principal.id, "_shell": (item, None)})
            return None
        link = None
        if context.get("single_public") and principal.key_id and not self.pending.full():
            link = self.corrections.link(principal.key_id, item, outcome, result, corrects, event["id"])
        return item, link

    @asynccontextmanager
    async def running(self):
        async with self.owners.transaction() as db:
            await db.execute("""CREATE TABLE IF NOT EXISTS minsh_events (
                principal TEXT NOT NULL, created TEXT NOT NULL, kind TEXT NOT NULL,
                outcome TEXT NOT NULL, event TEXT NOT NULL)""")
            await db.execute("""CREATE TABLE IF NOT EXISTS minsh_activity (
                principal TEXT NOT NULL, bucket TEXT NOT NULL, outcome TEXT NOT NULL,
                calls INTEGER NOT NULL, PRIMARY KEY(principal,bucket,outcome))""")
            await db.execute("""CREATE TABLE IF NOT EXISTS minsh_monitor (
                singleton INTEGER PRIMARY KEY CHECK(singleton=1), started TEXT NOT NULL)""")
            await db.execute("INSERT OR IGNORE INTO minsh_monitor VALUES(1,?)", (utc(),))
            await shell_stats.initialize(db)
            await self.prune(db)
        self.closing = False
        writer = asyncio.create_task(self._run())
        try:
            yield
        finally:
            self.diagnostics.close()
            self.closing = True
            self.wake.set()
            await writer
            self.corrections.pending.clear()

    async def _run(self):
        while not self.closing or not self.pending.empty() or self.failed:
            try:
                await asyncio.wait_for(self.wake.wait(), 3600)
                await asyncio.sleep(.075)
            except TimeoutError:
                pass
            self.wake.clear()
            await self.flush()

    @staticmethod
    async def prune(db):
        await db.execute("DELETE FROM minsh_shell_daily WHERE day < date('now','-6 days')")
        await db.execute("""DELETE FROM minsh_events WHERE created < date('now','-6 days')
            OR rowid <= (SELECT rowid FROM minsh_events ORDER BY rowid DESC LIMIT 1 OFFSET ?)""",
                         (MAX_ROWS,))
        await db.execute("""DELETE FROM minsh_activity WHERE bucket <
            CASE length(bucket) WHEN 10 THEN date('now','-29 days') ELSE date('now','-6 days') END""")

    async def flush(self):
        batch = [self.pending.get_nowait() for _ in range(min(BATCH, self.pending.qsize()))]
        failed, self.failed = self.failed, Counter()
        if not self.pending.empty():
            self.wake.set()
        try:
            async with self.owners.transaction() as db:
                principal = (await one(db, "SELECT principal FROM minsh_owner"))[0]
                increments = Counter()
                shell = []
                for hour, n in failed.items():
                    increments[hour, "auth"] += n
                    increments[hour[:10], "auth"] += n
                for item in batch:
                    if item["kind"] == "connection":
                        if not await one(db, """SELECT 1 FROM connectors WHERE connector_id=?
                                AND owner_principal_id=?""", (item["host"], principal)):
                            continue
                    elif item["principal"] != principal:
                        continue
                    else:
                        if observation := item.pop("_shell", None):
                            shell.append(observation)
                        if item["kind"] == "shell":
                            continue
                        prefix = "protocol_" if item["kind"] == "protocol" else ""
                        for size in (10, 13):
                            increments[item["time"][:size], prefix + item["outcome"]] += 1
                    data = {k: v for k, v in item.items() if k != "principal"}
                    await db.execute("INSERT INTO minsh_events VALUES(?,?,?,?,?)",
                                     (principal, item["time"], item["kind"],
                                      item.get("outcome", ""), json.dumps(data)))
                await db.executemany("""INSERT INTO minsh_activity VALUES(?,?,?,?)
                    ON CONFLICT(principal,bucket,outcome) DO UPDATE SET calls=calls+excluded.calls""",
                    [(principal, bucket, result, count) for (bucket, result), count in increments.items()])
                await shell_stats.store(db, shell)
                await self.prune(db)
        except Exception:
            self.gaps = True
            LOG.warning("Owner event storage unavailable")
        finally:
            for _ in batch:
                self.pending.task_done()

    async def summary(self, db, principal, today):
        daily = {}
        for row in await rows(db, """SELECT bucket,outcome,calls FROM minsh_activity
                WHERE principal=? AND length(bucket)=10 AND bucket BETWEEN date(?,'-6 days') AND ?""",
                (principal, today, today)):
            daily.setdefault(row[0], {})[row[1]] = row[2]
        return {"daily": daily, "started": (await one(db, "SELECT started FROM minsh_monitor"))[0],
                "gaps": self.gaps}

    async def history(self, db, principal, day, category, outcome, offset):
        # Keep access changes in their existing owner history. Unknown credentials are
        # represented only by an hourly total, never by a synthetic request.
        records = await rows(db, """WITH events AS (
            SELECT created, kind, outcome, event, rowid AS seq FROM minsh_events WHERE principal=?
            UNION ALL
            SELECT bucket || ':00:00Z','auth','auth',json_object('time',bucket || ':00:00Z',
                'kind','auth','count',calls,'reason','invalid_key'),0 FROM minsh_activity
                WHERE principal=? AND length(bucket)=13 AND outcome='auth'
            UNION ALL
            SELECT created,'access','',json_object('time',created,'kind','access',
                'reason',action,'target',target,'name',host),rowid FROM minsh_access_history
                WHERE rowid IN (SELECT rowid FROM minsh_access_history WHERE principal=? ORDER BY rowid DESC LIMIT 50)
            )
            SELECT event FROM events WHERE created >= date('now','-6 days')
                AND (?='' OR substr(created,1,10)=?) AND (?='' OR kind=?) AND (?='' OR outcome=?)
            ORDER BY created DESC,kind,seq DESC LIMIT 51 OFFSET ?""",
            (principal, principal, principal, day, day, category, category, outcome, outcome, offset))
        return {"events": [json.loads(r[0]) for r in records[:50]], "more": len(records) > 50,
                "gaps": self.gaps}


def mount_events(app, journal, headers):
    owners = journal.owners

    async def session(request, db):
        owner = await owners.session(db, request.cookies.get(owners.cookie, ""))
        return owner[0] if owner else None

    @app.get("/admin/events", include_in_schema=False)
    async def events(request: Request, day: str = "", category: str = "",
                     outcome: str = "", offset: int = 0):
        async with owners.transaction(write=False) as db:
            principal = await session(request, db)
            if not principal:
                raise HTTPException(401, "Sign in again.")
            if not 0 <= offset <= MAX_ROWS + 250:
                raise HTTPException(400, "Invalid offset.")
            page = await journal.history(db, principal, day, category, outcome, offset)
            return JSONResponse(page, headers=headers)

    @app.get("/admin/events/shell", include_in_schema=False)
    async def shell(request: Request, day: str = ""):
        async with owners.transaction(write=False) as db:
            if not await session(request, db):
                raise HTTPException(401, "Sign in again.")
            if day and (len(day) != 10 or not (await one(db, "SELECT date(?) = ?", (day, day)))[0]):
                raise HTTPException(400, "Invalid UTC date.")
            data = await shell_stats.read(db, day)
            return JSONResponse({**data, "gaps": journal.gaps}, headers=headers)

    @app.get("/admin/events/history", include_in_schema=False)
    async def history(request: Request, key: str, host: str):
        # Freeze the bounded metadata window once. Changing the live stream or
        # inserting new rows must not move the reader through an incident.
        async with owners.transaction(write=False) as db:
            principal = await session(request, db)
            if not principal:
                raise HTTPException(401, "Sign in again.")
            records = await rows(db, """SELECT event FROM minsh_events
                WHERE principal=? AND kind='call' AND created >= date('now','-6 days')
                AND json_extract(event,'$.key')=? AND json_extract(event,'$.host')=?
                ORDER BY created DESC,rowid DESC LIMIT ?""", (principal, key, host, MAX_ROWS))
            return JSONResponse({"events": [json.loads(r[0]) for r in reversed(records)]}, headers=headers)

    @app.get("/admin/stream", include_in_schema=False)
    async def stream(request: Request):
        async with owners.transaction(write=False) as db:
            principal = await session(request, db)
            if not principal:
                raise HTTPException(401, "Sign in again.")

        if len(journal.listeners) >= 32:
            raise HTTPException(503, "Too many open monitoring views.")

        async def frames():
            queue = asyncio.Queue(128)
            journal.listeners[queue] = principal
            try:
                yield "data: []\n\n"
                while True:
                    try:
                        batch = [await asyncio.wait_for(queue.get(), 10)]
                        await asyncio.sleep(.04)
                        while not queue.empty() and len(batch) < 64:
                            batch.append(queue.get_nowait())
                    except TimeoutError:
                        batch = []
                    # Never hold a SQLite transaction open while streaming or waiting.
                    async with owners.transaction(write=False) as db:
                        valid = await session(request, db) == principal
                    if not valid:
                        yield "event: expired\ndata: {}\n\n"
                        return
                    yield "data: " + json.dumps(batch) + "\n\n"
            finally:
                journal.listeners.pop(queue, None)

        return StreamingResponse(frames(), media_type="text/event-stream",
                                 headers={**headers, "X-Accel-Buffering": "no"})
