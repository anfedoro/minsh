# /// script
# requires-python = ">=3.11"
# dependencies = ["httpx==0.28.1", "mcp==1.30.0"]
# ///
"""MINSH Verify — run a Chat Completions + MCP trial or summarize local logs.

uv run verify.py --mcp http://localhost:3600/mcp --prompt 'List available hosts.'
uv run verify.py --stdio 'minsh stdio' --file prompt.txt
uv run verify.py --report runs/*.jsonl chat-export-*.json

Set MCP_TOKEN for HTTP and MODEL_API_KEY for the model. For multiple HTTP
servers use --mcp NAME=URL with NAME_MCP_TOKEN. Use test grants only. Tools
can execute actions. No approvals are granted. Logs omit prompts, arguments
and returned data unless --trace is used. Keep traces private.
"""

import argparse
import asyncio
import json
import os
import re
import shlex
import sys
import time
from collections import Counter
from contextlib import AsyncExitStack
from datetime import UTC, datetime
from hashlib import sha256
from pathlib import Path

import httpx
from mcp import ClientSession, StdioServerParameters
from mcp.client.stdio import stdio_client
from mcp.client.streamable_http import streamable_http_client


def classify(args, text, failed):
    """Keep only fixed labels, never paths, arguments or error text."""
    cmd = args.get("command", "") if isinstance(args, dict) else ""
    if not isinstance(cmd, str):
        cmd = ""
    verb = cmd.split(maxsplit=1)[0] if cmd.strip() else ""
    op = (
        verb
        if verb
        in [
            "ls",
            "tree",
            "cat",
            "grep",
            "find",
            "help",
            "head",
            "tail",
            "echo",
            "sed",
            "wc",
            "diff",
            "nohup",
            "kill",
        ]
        else "tool"
    )
    if not failed:
        return op, "ok"
    lower = text.lower()
    if "special character ';'" in lower:
        return op, "semicolon"
    if "filter " in lower and re.search(r"\|\s*grep\s+-\w*i", cmd):
        return op, "grep-i-filter"
    if cmd.endswith(" --help"):
        return op, "help"
    for marker, category in [
        ("access denied", "unavailable-or-denied"),
        ("confirmation", "confirmation"),
        ("timed out", "timeout"),
        ("limit exceeded", "limit"),
        ("invalid command", "syntax"),
        ("filter ", "filter"),
    ]:
        if marker in lower:
            return op, category
    return op, "tool-error"


def report(paths):
    counts, failures, runs = Counter(), Counter(), Counter()
    for path in paths:
        raw = Path(path).read_text(encoding="utf-8-sig")
        if path.endswith(".jsonl"):
            for line in raw.splitlines():
                row = json.loads(line)
                if row.get("event") == "summary":
                    runs["completed" if row.get("completed", True) else "incomplete"] += 1
                    for k in ("input", "cached", "output", "unknown_cache_steps"):
                        runs[k] += row.get(k, 0)
                if row.get("event") == "interrupted":
                    runs["interrupted"] += 1
                if row.get("event") == "call":
                    counts[row["op"]] += 1
                    if row["category"] != "ok":
                        failures[row["op"], row["category"]] += 1
            continue
        data = json.loads(raw)
        for doc in data if isinstance(data, list) else [data]:
            for msg in doc["chat"]["history"]["messages"].values():
                output = msg.get("output") or []
                replies = {r["call_id"]: r for r in output if r["type"] == "function_call_output"}
                for call in output:
                    if call["type"] != "function_call" or not call["name"].lower().endswith(
                        "minsh"
                    ):
                        continue
                    reply = replies.get(call["call_id"], {})
                    try:
                        args = json.loads(call["arguments"])
                    except (ValueError, TypeError):
                        args = {}
                    failed = call.get("status") == "failed" or reply.get("status") != "completed"
                    content = reply.get("output", "")
                    if isinstance(content, list):
                        content = " ".join(
                            x.get("text", "") for x in content if isinstance(x, dict)
                        )
                    op, category = classify(args, str(content), failed)
                    counts[op] += 1
                    if failed:
                        failures[op, category if reply else "missing-reply"] += 1
    print(f"{len(paths)} logs, {counts.total()} calls, {failures.total()} failures")
    if runs:
        print(json.dumps(runs))
    for (op, category), n in failures.most_common():
        print(f"{op:10} {category:24} {n}/{counts[op]}")


def auth(env):
    return {"Authorization": "Bearer " + os.environ[env]} if os.getenv(env) else {}


async def discover(stack, options):
    registry, tools = {}, []
    for i, spec in enumerate(options.mcp + options.stdio):
        if i < len(options.mcp):
            prefix, url = "", spec
            if re.match(r"^[A-Za-z][A-Za-z0-9_]*=", spec):
                prefix, url = spec.split("=", 1)
            token = prefix.upper() + "_MCP_TOKEN" if prefix else "MCP_TOKEN"
            client = await stack.enter_async_context(
                httpx.AsyncClient(headers=auth(token), timeout=180)
            )
            transport = streamable_http_client(url, http_client=client)
        else:
            prefix = f"local{i}"
            exe, *argv = shlex.split(spec)
            transport = stdio_client(StdioServerParameters(command=exe, args=argv))
        read, write, *_ = await stack.enter_async_context(transport)
        session = await stack.enter_async_context(ClientSession(read, write))
        await session.initialize()
        cursor = None
        while True:
            page = await session.list_tools(cursor=cursor)
            for tool in page.tools:
                name = (
                    f"{prefix}__{tool.name}"
                    if prefix and len(options.mcp + options.stdio) > 1
                    else tool.name
                )
                if name in registry:
                    raise ValueError("Duplicate tool name. Use distinct NAME=URL prefixes.")
                registry[name] = session, tool.name
                tools.append(
                    {
                        "type": "function",
                        "function": {
                            "name": name,
                            "description": tool.description or "",
                            "parameters": tool.inputSchema,
                        },
                    }
                )
            cursor = page.nextCursor
            if not cursor:
                break
    if not tools:
        raise ValueError("No tools discovered")
    return registry, tools


async def run(options, prompt, log):
    started = time.monotonic()
    totals = Counter()
    messages = [{"role": "user", "content": prompt}]
    async with AsyncExitStack() as stack:
        registry, tools = await discover(stack, options)
        log(
            "discovery",
            model=options.model,
            prompt_id=sha256(prompt.encode()).hexdigest()[:16],
            temperature=options.temperature,
            tools=list(registry),
            schema_bytes=len(json.dumps(tools).encode()),
        )
        client = await stack.enter_async_context(
            httpx.AsyncClient(headers=auth("MODEL_API_KEY"), timeout=600)
        )
        step = 0
        while True:
            step += 1
            if options.steps and step > options.steps:
                raise RuntimeError("Step limit reached")
            t = time.monotonic()
            body = {"model": options.model, "messages": messages, "tools": tools, "stream": False}
            if options.temperature is not None:
                body["temperature"] = options.temperature
            response = await client.post(options.base.rstrip("/") + "/chat/completions", json=body)
            response.raise_for_status()
            data = response.json()
            choice = data["choices"][0]
            msg = choice["message"]
            usage = data.get("usage") or {}
            timing = data.get("timings") or {}
            cached = (usage.get("prompt_tokens_details") or {}).get(
                "cached_tokens", timing.get("cache_n")
            )
            metrics = {
                "input": usage.get("prompt_tokens"),
                "cached": cached,
                "output": usage.get("completion_tokens"),
            }
            totals.update({k: v for k, v in metrics.items() if isinstance(v, int)})
            if cached is None:
                totals["unknown_cache_steps"] += 1
            calls = msg.get("tool_calls") or []
            log(
                "model",
                step=step,
                seconds=round(time.monotonic() - t, 3),
                calls=len(calls),
                finish=choice.get("finish_reason"),
                generation_tps=timing.get("predicted_per_second"),
                prompt_tps=timing.get("prompt_per_second"),
                **metrics,
            )
            if not calls:
                print(msg.get("content") or "")
                completed = (
                    totals["calls"] > totals["errors"] and choice.get("finish_reason") == "stop"
                )
                if not totals["unknown_cache_steps"] and "input" in totals:
                    totals["uncached_input"] = totals["input"] - totals["cached"]
                log(
                    "summary",
                    completed=completed,
                    steps=step,
                    seconds=round(time.monotonic() - started, 3),
                    **totals,
                )
                return 0 if completed else 2
            messages.append(
                {
                    k: msg[k]
                    for k in ("role", "content", "reasoning_content", "tool_calls")
                    if k in msg
                }
            )
            for call in calls:
                fn = call["function"]
                name, args = fn["name"], {}
                t = time.monotonic()
                try:
                    args = json.loads(fn["arguments"])
                    if not isinstance(args, dict) or name not in registry:
                        raise ValueError
                except (TypeError, ValueError):
                    text, failed, category = (
                        "Unknown tool or invalid JSON object",
                        True,
                        "invalid-call",
                    )
                    op = "tool"
                else:
                    session, target = registry[name]
                    result = await session.call_tool(target, args)
                    failed = result.isError
                    if any(block.type != "text" for block in result.content):
                        raise ValueError("Only text and structured MCP results are supported")
                    text = "\n".join(block.text for block in result.content)
                    if not text and result.structuredContent is not None:
                        text = json.dumps(result.structuredContent, ensure_ascii=False)
                    op, category = classify(args, text, failed)
                totals["calls"] += 1
                totals["errors"] += int(failed)
                trace = {"arguments": args, "result": text} if options.trace else {}
                log(
                    "call",
                    step=step,
                    tool=name if name in registry else "unknown",
                    op=op,
                    category=category,
                    seconds=round(time.monotonic() - t, 3),
                    result_bytes=len(text.encode()),
                    **trace,
                )
                messages.append(
                    {
                        "role": "tool",
                        "tool_call_id": call["id"],
                        "content": ("Tool error: " if failed else "") + text,
                    }
                )


def main():
    parser = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument("--prompt")
    source.add_argument("--file", type=Path, help="UTF-8 prompt file, or - for stdin")
    source.add_argument(
        "--report", nargs="+", help="Summarize JSONL runs and MINSH calls in Open WebUI exports"
    )
    parser.add_argument("--mcp", action="append", default=[], help="[NAME=]Streamable HTTP URL")
    parser.add_argument(
        "--stdio", action="append", default=[], help="Trusted local MCP program and arguments"
    )
    parser.add_argument("--model", default=os.getenv("MODEL", "Muse-Glimmer-1.5-30B"))
    parser.add_argument("--base", default=os.getenv("MODEL_BASE", "http://127.0.0.1:8000/v1"))
    parser.add_argument("--temperature", type=float)
    parser.add_argument("--steps", type=int, help="Optional maximum model requests")
    parser.add_argument("--log", type=Path, help="New JSONL file (default: runs/ beside verify.py)")
    parser.add_argument(
        "--trace", action="store_true", help="Include raw arguments and results in private log"
    )
    options = parser.parse_args()
    if options.report:
        return report(options.report)
    if len(options.mcp) > 1 and not all(
        re.match(r"^[A-Za-z][A-Za-z0-9_]*=", url) for url in options.mcp
    ):
        parser.error("Use NAME=URL for each HTTP connection when comparing servers")
    if not (options.stdio or options.mcp):
        parser.error("Provide --mcp or --stdio")
    prompt = (
        options.prompt
        if options.prompt is not None
        else (
            sys.stdin.read()
            if str(options.file) == "-"
            else options.file.read_text(encoding="utf-8")
        )
    )
    if options.steps is not None and options.steps < 1:
        parser.error("--steps must be positive")
    path = options.log or Path(__file__).resolve().with_name("runs") / datetime.now(UTC).strftime(
        "%Y%m%dT%H%M%S.%fZ.jsonl"
    )
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    print(f"Log {path}", file=sys.stderr)
    with open(path, "x", encoding="utf-8", opener=lambda p, flags: os.open(p, flags, 0o600)) as f:

        def log(event, **fields):
            row = {"event": event, **fields}
            print(json.dumps(row, ensure_ascii=False), file=f, flush=True)
            print(
                json.dumps({k: v for k, v in row.items() if k not in ("arguments", "result")}),
                file=sys.stderr,
            )

        try:
            return asyncio.run(run(options, prompt, log))
        except Exception as exc:  # noqa: BLE001 - avoid printing provider bodies and URLs
            while isinstance(exc, ExceptionGroup):
                exc = exc.exceptions[0]
            log(
                "interrupted",
                error=type(exc).__name__,
                http=exc.response.status_code if isinstance(exc, httpx.HTTPStatusError) else None,
            )
            return 1


if __name__ == "__main__":
    sys.exit(main())
