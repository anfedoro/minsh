"""Summarize MINSH calls in an Open WebUI export without printing private content."""

import argparse
import json
import re
import shlex
from collections import Counter
from pathlib import Path


def command_words(arguments):
    try:
        if isinstance(arguments, str):
            arguments = json.loads(arguments)
        line = arguments["command"]
        if not isinstance(line, str):
            return []
        lexer = shlex.shlex(line, posix=True, punctuation_chars="|")
        lexer.commenters = ""
        lexer.whitespace_split = True
        return list(lexer)
    except (ValueError, KeyError, TypeError):
        return []


def operation(words):
    """Only print known operators. Paths, tool names and values may be sensitive."""
    if not words:
        return "unknown"
    background = words[0] == "nohup"
    if background:
        words = words[1:]
    piped = len(words) >= 3 and words[0] == "echo" and words[2] == "|"
    if piped:
        words = words[3:]
    if not words:
        return "unknown"
    op = words[0]
    if op == "help" or words[1:] == ["--help"]:
        op = "help"
    elif op.startswith("/"):
        op = "tool"
    elif op not in ("ls", "tree", "cat", "find", "grep", "kill"):
        op = "unknown"
    return (
        ("nohup " if background else "")
        + ("echo | " if piped else "")
        + op
        + (" | filter" if "|" in words else "")
    )


JOB_PATH = re.compile(
    r"(/[^/]+\.host/proc/([0-9]+))(?:/(status|progress|result|stderr))?"
)
STATES = ("queued", "running", "succeeded", "failed", "cancelled", "interrupted")


def job_records(blocks):
    """Read direct and Open WebUI wrapped job responses without printing their data."""
    for block in blocks:
        if block.get("type") != "input_text":
            continue
        text = block.get("text")
        if not isinstance(text, str) or not text.lstrip().startswith("{"):
            continue
        try:
            data = json.loads(text)
        except (ValueError, RecursionError):
            continue
        yield data
        if isinstance(data.get("results"), list):
            yield from (item for item in data["results"] if isinstance(item, dict))


def trace_details(words, blocks, jobs, completed):
    details = []
    images = sum(b.get("type") == "input_image" for b in blocks)
    if images:
        details.append(f"image blocks {images}")
    if words[:1] == ["nohup"] and completed:
        for record in job_records(blocks):
            path = record.get("path")
            match = JOB_PATH.fullmatch(path) if isinstance(path, str) else None
            if match and not match[3] and match[2] == str(record.get("pid")):
                number = jobs.setdefault(path, len(jobs) + 1)
                details.append(f"job #{number} submitted")
                break
    elif len(words) >= 2 and words[0] in ("cat", "kill", "ls"):
        match = JOB_PATH.fullmatch(words[1].rstrip("/"))
        if match:
            number = jobs.get(match[1])
            action = match[3] or words[0]
            details.append(
                f"job #{number} {action}" if number else f"unmatched job {action}"
            )
            if action == "status" and completed:
                for record in job_records(blocks):
                    state = record.get("status")
                    if state in STATES and str(record.get("pid")) == match[2]:
                        details.append(state)
                        break
    return "".join("  " + label for label in details)


def failure_kind(reply):
    # Never echo arbitrary errors, command lines or downstream results.
    labels = {
        "invalid command or arguments": "invalid command or arguments",
        "Invalid command or host path": "invalid route",
        "unquoted special character": "quoting required",
        "invalid tool path": "invalid tool path",
        "invalid PDF options": "PDF options",
        "use --depth": "depth option",
        "missing required --": "missing argument",
        "invalid --": "invalid parameter",
        "pipeline input incomplete": "partial search",
        "unknown or ambiguous option: use a JSON object": "unknown or ambiguous option",
        "object unavailable or access denied": "unavailable or denied",
        "unknown tool argument": "unknown tool argument",
        "ls accepts one path": "multiple ls paths",
        "arguments do not match the input schema": "schema mismatch",
        "downstream tool response unavailable, outcome unknown": "outcome unknown",
        "downstream tool returned an error": "tool error",
    }
    for block in reply.get("output") or []:
        if not isinstance(block, dict):
            continue
        text = block.get("text", "")
        if not isinstance(text, str):
            continue
        if text.startswith("{"):
            try:
                text = json.loads(text).get("error", "")
            except ValueError:
                continue
        if isinstance(text, str):
            for prefix, label in labels.items():
                if text.startswith(prefix):
                    return "  " + label
    return ""


def turns(history, all_branches):
    messages = history["messages"]
    current = history["currentId"]
    chain = []
    visited = set()
    while current is not None:
        if current in visited:
            raise ValueError
        visited.add(current)
        message = messages[current]
        if message["role"] == "assistant":
            chain.append(message)
        current = message["parentId"]
    for message in reversed(chain):
        yield "main", message
    if all_branches:
        for mid, message in messages.items():
            if mid not in visited and message["role"] == "assistant":
                yield "alternate", message


def usage_line(usage):
    # Only the recorded turn totals. Per-request aliases can overlap them.
    if not isinstance(usage, dict):
        return "Turn tokens unavailable"

    def count(value):
        return value if type(value) is int and value >= 0 else None

    inputs = count(usage.get("input_tokens"))
    outputs = count(usage.get("output_tokens"))
    details = usage.get("input_tokens_details")
    cached = count(details.get("cached_tokens")) if isinstance(details, dict) else None
    if inputs is None or outputs is None:
        return "Turn tokens unavailable"
    cache = "cached unknown"
    if cached is not None and cached <= inputs:
        cache = f"cached {cached}  uncached {inputs - cached}"
    suffix = "  incomplete" if usage.get("incomplete") else ""
    return f"Turn tokens  input {inputs}  {cache}  output {outputs}{suffix}"


def report(chat, all_branches=False, usage=False, trace=False):
    totals = Counter()
    main_jobs = {}
    for i, (branch, message) in enumerate(turns(chat["history"], all_branches), 1):
        jobs = main_jobs if branch == "main" else {}
        events = message.get("output") or []
        calls = [e for e in events if e.get("type") == "function_call"]
        outputs = [e for e in events if e.get("type") == "function_call_output"]
        replies = {e.get("call_id"): e for e in outputs}
        ids = Counter(e.get("call_id") for e in calls)
        output_ids = Counter(e.get("call_id") for e in outputs)
        final = "yes" if (message.get("content") or "").strip() else "no"
        yield f"{branch} turn {i}  final text {final}"
        lengths, counts = Counter(), Counter()
        if usage:
            yield usage_line(message.get("usage"))
        for event in calls:
            name = event.get("name")
            if name in ("recall_memories", "list_available_skills"):
                label = "hidden" if event.get("hidden") else "context"
                yield f"  {label}  {name}"
                continue
            if name != "MCP_minsh":
                if trace:
                    label = (
                        name
                        if name in ("write_todos", "display_file")
                        else "other tool"
                    )
                    yield f"  non-MINSH  {label}"
                continue
            key = event.get("call_id")
            status = "unknown"
            matched = key and ids[key] == output_ids[key] == 1
            blocks = []
            if matched:
                result = replies[key].get("status")
                blocks = [
                    b for b in replies[key].get("output") or [] if isinstance(b, dict)
                ]
                if result == "failed" or event.get("status") == "failed":
                    status = "failed"
                elif result == "completed":
                    status = "completed"
            totals[status] += 1
            duration = event.get("duration")
            time = ""
            if isinstance(duration, (int, float)) and 0 <= duration < 86400:
                time = f"  {duration:.3f}s"
            error = failure_kind(replies[key]) if status == "failed" else ""
            words = command_words(event.get("arguments"))
            op = operation(words)
            details = (
                trace_details(words, blocks, jobs, status == "completed")
                if trace
                else ""
            )
            if usage and matched:
                lengths[op] += sum(
                    len(b["text"])
                    for b in blocks
                    if b.get("type") == "input_text" and isinstance(b.get("text"), str)
                )
                counts[op] += 1
            yield f"  {totals.total():02}  {status:9}  {op}{time}{error}{details}"
        for op, size in lengths.most_common():
            yield f"  MINSH text  {op}  calls {counts[op]}  characters {size}"
    yield f"MINSH {totals.total()}  completed {totals['completed']}  failed {totals['failed']}  unknown {totals['unknown']}"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("export", type=Path)
    parser.add_argument(
        "--trace",
        action="store_true",
        help="Mark returned image blocks, job activity and other chat tools without printing paths or IDs.",
    )
    parser.add_argument(
        "--usage",
        action="store_true",
        help="Show turn token totals and matched MINSH response text lengths.",
    )
    parser.add_argument(
        "--all-branches",
        action="store_true",
        help="Include alternate assistant messages once each",
    )
    args = parser.parse_args()
    try:
        data = json.loads(args.export.read_text(encoding="utf-8"))
        for i, entry in enumerate(data if isinstance(data, list) else [data], 1):
            print(f"Chat {i}")
            print(
                *report(
                    entry.get("chat", entry), args.all_branches, args.usage, args.trace
                ),
                sep="\n",
            )
    except (OSError, KeyError, TypeError, AttributeError, ValueError, RecursionError):
        parser.error("Cannot read Open WebUI chat history. Check the export format.")


if __name__ == "__main__":
    main()
