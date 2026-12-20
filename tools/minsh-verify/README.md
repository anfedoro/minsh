# MINSH Verify

Use MINSH Verify to see how a model solves a task through MCP without a chat UI.
It gives the model the available tools, executes the calls it requests and
returns the results until the model answers. Repeat the same prompt across
models or MINSH versions to spot recurring command errors and compare tool
calls, latency and token usage. Check the final answer against the expected
result separately.

Run these examples from this directory with `uv` and an OpenAI-compatible
Chat Completions API that supports tool calling. Set `--base` to the model API
base URL and `--model` to the model ID. Set `MODEL_API_KEY` if the API requires
authentication. Use a read-only test profile or key. Allowed tools run immediately.

## Test the local client

With a configured `minsh` on your PATH, `--stdio` starts the client directly.
This works without a MINSH server.

```sh
uv run verify.py \
  --base http://127.0.0.1:8000/v1 \
  --model Muse-Glimmer-1.5-30B \
  --stdio 'minsh stdio' \
  --prompt 'Use MINSH to list the available hosts and their resources.'
```

## Test through the gateway

Set `MCP_TOKEN` to a MINSH test API key. Point `--mcp` at the gateway's
Streamable HTTP endpoint. The same prompt now tests what that key can see.

```sh
uv run verify.py \
  --base http://127.0.0.1:8000/v1 \
  --model Muse-Glimmer-1.5-30B \
  --mcp http://localhost:3600/mcp \
  --prompt 'Use MINSH to list the available hosts and their resources.'
```

Each run starts a fresh conversation, prints the answer and saves a JSONL
log in `runs/`. Use `--file prompt.txt` instead of `--prompt` for longer tasks.
Run `uv run verify.py --report runs/*.jsonl` to summarize usage and recurring
errors. Keep `--trace` logs private because they include raw tool arguments
and results.
