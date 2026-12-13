import ast
import json
import subprocess
import sys
from pathlib import Path


def test_openwebui_export(tmp_path):
    def call(key, line):
        return {
            "type": "function_call",
            "name": "MCP_minsh",
            "call_id": key,
            "arguments": json.dumps({"command": line}),
        }

    def result(key, status, text):
        return {
            "type": "function_call_output",
            "call_id": key,
            "status": status,
            "output": [{"type": "input_text", "text": text}],
        }

    secret = "PRIVATE_PAYLOAD"
    messages = {
        "alternate": {
            "role": "assistant",
            "parentId": "first",
            "content": "",
            "output": [
                call("missing", f"cat /{secret}"),
                call("dropped", f"/{secret}"),
                result(
                    "dropped",
                    "failed",
                    "downstream tool response unavailable, outcome unknown. " + secret,
                ),
                call("rejected", f"/{secret}"),
                result(
                    "rejected", "failed", "downstream tool returned an error " + secret
                ),
            ],
        },
        "second": {
            "usage": {
                "input_tokens": 10,
                "output_tokens": 4,
                "input_tokens_details": {"cached_tokens": 11},
                "completion_tokens": 998,
                "prompt_tokens": 999,
            },
            "role": "assistant",
            "parentId": "first",
            "content": secret,
            "output": [call("same", "ls /"), result("same", "completed", secret)],
        },
        "first": {
            "usage": {
                "input_tokens": 120,
                "output_tokens": 12,
                "input_tokens_details": {"cached_tokens": 100},
            },
            "role": "assistant",
            "parentId": None,
            "content": secret,
            "output": [
                {
                    "type": "function_call",
                    "name": "recall_memories",
                    "hidden": True,
                    "call_id": "mem",
                },
                result("mem", "completed", secret),
                call("same", f"/{secret} --stats true"),
                call("next", f"echo '{{}}' | /{secret} | tail -2"),
                result("next", "completed", secret),
                result(
                    "same",
                    "failed",
                    json.dumps({"error": "unknown tool argument. " + secret}),
                ),
            ],
        },
    }
    export = tmp_path / "chat.json"
    export.write_text(
        json.dumps(
            [{"chat": {"history": {"currentId": "second", "messages": messages}}}]
        )
    )
    script = Path(__file__).parents[1] / "deploy/inspect-openwebui.py"
    # This standalone command also runs outside the server's Python 3.14 venv.
    ast.parse(script.read_text(encoding="utf-8"), feature_version=(3, 10))
    stats = subprocess.check_output(
        [sys.executable, "-IB", script, export, "--usage", "--all-branches"], text=True
    )
    assert "Turn tokens  input 120  cached 100  uncached 20  output 12" in stats
    assert "Turn tokens  input 10  cached unknown  output 4" in stats
    assert "Turn tokens unavailable" in stats
    assert f"MINSH text  ls  calls 1  characters {len(secret)}" in stats
    assert all(v not in stats for v in (secret, "998", "999"))
    for extra in [[], ["--all-branches"]]:
        out = subprocess.check_output(
            [sys.executable, "-IB", script, export, *extra], text=True
        )
        assert secret not in out
        assert "hidden  recall_memories" in out
        assert "01  failed     tool  unknown tool argument" in out
        assert "02  completed  echo | tool | filter" in out
        assert "03  completed  ls" in out
        if extra:
            assert "alternate turn 3  final text no" in out
            assert "05  failed     tool  outcome unknown" in out
            assert "06  failed     tool  tool error" in out
            assert "MINSH 6  completed 2  failed 3  unknown 1" in out
        else:
            assert "alternate" not in out
            assert "MINSH 3  completed 2  failed 1  unknown 0" in out


def test_trace_jobs_images_and_other_tools(tmp_path):
    private = "PRIVATE_PAYLOAD"
    pid = "123456789012345678901234567890"
    path = f"/{private}.host/proc/{pid}"

    def call(key, line, name="MCP_minsh"):
        return {
            "type": "function_call",
            "call_id": key,
            "name": name,
            "arguments": {"command": line},
        }

    def reply(key, data, image=False):
        blocks = [{"type": "input_text", "text": json.dumps(data)}]
        if image:
            blocks.append({"type": "input_image", "image_url": private})
        return {
            "type": "function_call_output",
            "call_id": key,
            "status": "completed",
            "output": blocks,
        }

    job = {"pid": pid, "path": path}
    messages = {
        "first": {
            "role": "assistant",
            "parentId": None,
            "output": [
                call("a", f"nohup find /{private}.host/docs | wc -l"),
                reply("a", {"results": [private, job]}),
                call("b", f"cat /{private}.host/file.pdf --pages 2 --format image"),
                reply("b", private, image=True),
                call("c", private, "display_file"),
                call("d", private, private),
            ],
        },
        "last": {
            "role": "assistant",
            "parentId": "first",
            "output": [
                call("a", f"cat {path}/status"),
                reply("a", {"pid": pid, "status": "succeeded", "target": private}),
                call("b", f"cat {path}/result"),
                reply("b", 4),
                call("c", f"cat /other.host/proc/{pid}/status"),
                reply("c", {"pid": pid, "status": private}),
                call("d", f"cat {path}/progress"),
                reply("d", private, image=True),
                reply("d", private, image=True),
            ],
        },
    }
    export = tmp_path / "chat.json"
    export.write_text(
        json.dumps({"history": {"currentId": "last", "messages": messages}})
    )
    script = Path(__file__).parents[1] / "deploy/inspect-openwebui.py"
    cmd = [sys.executable, "-IB", script, export]
    plain = subprocess.check_output(cmd, text=True)
    assert "image blocks" not in plain and "job #" not in plain
    trace = subprocess.check_output([*cmd, "--trace", "--usage"], text=True)
    assert private not in trace and pid not in trace
    assert "job #1 submitted" in trace
    assert "job #1 status  succeeded" in trace
    assert "job #1 result" in trace
    assert "unmatched job status" in trace
    assert "unknown    cat  job #1 progress" in trace
    assert trace.count("image blocks") == 1
    assert "non-MINSH  display_file" in trace
    assert "non-MINSH  other tool" in trace
    assert (
        trace.splitlines()[-1]
        == plain.splitlines()[-1]
        == "MINSH 6  completed 5  failed 0  unknown 1"
    )
