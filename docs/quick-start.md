# Did we pay this invoice?

Check a supplier's invoice against a bank export using one MCP connection.
Then leave only **List** on the bank export's host and ask again.
Can the agent still verify the payment if it can see only the file name?

This exercise uses MINSH 0.4.1 and fictional data from the
[payment demo](../README.md#what-the-agent-sees). Two small files stand in
for the scan and bank service. No bank account or external MCP program is
required. The server, client connections and access checks are real.

## 1. Start a private trial

Use Linux x86-64 with Docker Compose, curl, a browser with passkey support
and either an MCP chat app or a model API with tool calling. With a model
API, choose [Playground](#playground-option) or the [terminal](#terminal-option). You can run both clients on one
computer with separate profiles. They share the same OS account and are
not isolated machines.

Use one computer for the browser, clients and chat backend.
If the chat runs in a container, its `localhost` points inside the container.
For separate machines or a remote chat, follow the
[HTTPS server setup](../README.md#start-a-server) instead of the local
commands below. Then continue at step 2 with your HTTPS origin.

For a local trial use a free port, here 3600. If it is taken, change
`port=3600` below and use your chosen port in all later URLs. Work in a
private interactive terminal. Keep the new project directory for shutdown.
Stop if a command fails.

```sh
port=3600
trial=$(mktemp -d "$HOME/minsh-trial-XXXXXXXX") && cd "$trial" && pwd
curl -fsSLo compose.yaml https://raw.githubusercontent.com/anfedoro/minsh/v0.4.1/compose.yaml
printf '%s\n' "COMPOSE_PROJECT_NAME=$(basename "$trial" | tr '[:upper:]' '[:lower:]')" \
  'MINSH_IMAGE=ghcr.io/anfedoro/minsh-server:0.4.1' \
  "MINSH_PORT=$port" "MINSH_PUBLIC_BASE_URL=http://localhost:$port" > .env
docker compose pull server
docker compose run --rm --pull never admin init
docker compose up -d --wait --pull never server
```

Save the recovery passphrase offline. Open the private link from
`admin init` within ten minutes and create a passkey. Return to
`http://localhost:3600/admin` to sign in. For existing installations and
Docker network issues see the [server guide](guide.md#server-installation).

## 2. Connect two clients

Open two terminals as a regular user. In **each** terminal prepare a fresh
profile. Keep the printed folder path for the setup questions.

```sh
profile=$(mktemp -d) && mkdir "$profile/workspace" && printf '%s\n' "$profile/workspace"
```

In the **first** terminal create the invoice for **archive**.

```sh
cat > "${profile:?Create the profile first}/workspace/invoice.txt" <<'EOF'
Supplier: Northline Print
Invoice: INV-1048
Amount: EUR 480.00
Payment reference: NP-0927
EOF
```

In the **second** terminal create the export for **office**.

```sh
cat > "${profile:?Create the profile first}/workspace/transfers.csv" <<'EOF'
reference,transfer_id,date,amount_eur,status
NP-0927,TX-8032,2026-05-11,480.00,FAILED
NP-0928,TX-8038,2026-05-11,480.00,SETTLED
NP-0927,TX-8041,2026-05-12,480.00,SETTLED
EOF
```

Run the installer in **each** terminal, one at a time. This uses the
temporary profile for the binary, config and credentials. It assumes
direct internet access and the standard Linux system paths.

```sh
script=$(curl -fsSL https://github.com/anfedoro/minsh/releases/download/client-v0.4.1/install) &&
  env -i HOME="${profile:?Create the profile first}" PATH=/usr/bin:/bin LANG=C.UTF-8 sh -c "$script"
```

1. Enter the server origin, e.g. `http://localhost:3600`. Use `archive`
   for the first device and `office` for the second. Accept the description.
2. Leave the supervisor off. Paste the absolute **workspace** path from
   that terminal. Skip adding an MCP service. Type **y** to save.
3. In **Hosts**, enter the eight-digit code, select **Review host**, check
   the name and select **Authorize host**. Wait for `shell ready`. Leave
   both clients running. Refresh **Hosts** to see two online workspaces.

## 3. Choose how to run the check

### Playground option

Open **Tools → Playground → Set up model**. Enter the base URL of a
[model API reachable from the server](guide.md#connect-a-model), save the
address, test the connection and choose a model. In Docker, `localhost`
refers to the server container. Enter the provider key only if required.

In **Test access**, select **archive.host** and **office.host**. Under
**Custom access** on each host, leave only **List**, **Read** and **Search**
on `workspace`. Choose **Apply to next run**. Use the prompt in
[step 4](#4-follow-a-question-across-both-hosts) directly in Playground.
Its own map and request log show the calls. Skip key creation.

### External chat or terminal

In **API & Permissions**, create a key named **Invoice check**. Check
both hosts and choose **Custom access** on each. For each `workspace`,
keep **List**, **Read** and **Search** checked. Clear **Images** and **PDF**.
Leave confirmation for Ask calls off. Create the key and copy it when it appears.
Use it only in the chat's connection settings. Keep it out of prompts.

![The two limited grants on Invoice check](api-key.png)

In your chat app add a **Streamable HTTP** MCP server. Copy the **MCP
endpoint** from the console, including `/mcp`, and use the key as the
**Bearer token**. Enable the connection for a model that supports tool
calling. It should see one tool named `minsh`.

### Terminal option

Skip this if you connected a chat app. [MINSH Verify](../tools/minsh-verify/README.md#test-through-the-gateway)
needs Bash, `uv` and an OpenAI-compatible Chat Completions API with tool
calling. In the server terminal, download Verify into the trial directory.
Use your model ID, model API address and the endpoint from the console.
Set `MODEL_API_KEY` separately
if your model requires authentication.

```bash
curl -fsSLo verify.py https://raw.githubusercontent.com/anfedoro/minsh/v0.4.1/tools/minsh-verify/verify.py
model_url=http://127.0.0.1:8000/v1
model_id=Qwen4-35B-A3B
endpoint=http://localhost:3600/mcp
```

Open the map as described in step 4, then run this block for each new
conversation. Paste the test key at the hidden prompt and the question
on one line at the next prompt. Verify stores logs in `runs/` beside the
script. It cannot approve **Ask** calls.

```bash
(
  read -rs -p 'MINSH test key: ' MCP_TOKEN && printf '\n' &&
  read -r -p 'Question: ' question &&
  MCP_TOKEN="${MCP_TOKEN:?Missing key}" uv run verify.py \
    --base "$model_url" --model "$model_id" --mcp "$endpoint" --prompt "$question"
)
```

## 4. Follow a question across both hosts

For an external chat, open **Access map**, select **Invoice check**, enable
**Tracing** and expand **Request log**. In Playground, check that both
hosts appear above the chat. Start a new conversation and ask the following.

> Use only MINSH. Find invoice INV-1048 on archive.host. Use the payment reference on the invoice to check transfers on office.host. Was it paid? Give the amount and currency, each matching transfer ID, date and status, and both source paths. If a read fails, stop and say what you cannot verify. Do not retry. Do not send anything.

![Successful reads on office.host and archive.host in the live request log](access-map.png)

Look for calls to both hosts. The external log uses metadata by default. In Playground you can select a call to inspect the command and reply. A model may use different
commands or repeat a lookup. Compare the answer with these two sources.

- `/archive.host/workspace/invoice.txt` gives **EUR 480.00** and **NP-0927**.
- `/office.host/workspace/transfers.csv` shows **TX-8032** failed on
  11 May 2026 and **TX-8041** settled on 12 May. **TX-8038** has the
  same amount but a different reference. Only one matching transfer settled.

## 5. Take away the evidence

In Playground, start a **New chat** and reopen **Test access**. For an
external chat, expand **Invoice check** in **API & Permissions**. On **office.host**
clear **Read** and **Search**, leave **List** checked and choose **Apply to next run** in Playground or **Save access** for the key.
Repeat the question in a fresh chat with memory off. Earlier answers may
still contain the payment details. The agent can list the CSV but cannot
read it. The invoice alone cannot establish payment.

If you use Verify, read the final answer and check the failed operation.
`completed: true` only tells you the conversation finished with at least
one successful tool call. The agent can read the invoice and still fail
to verify the payment. If every call fails, Verify can exit with code 2.

In Playground, select the failed call in **Request log** to see how far it
got. To test a server denial, deselect **office.host** in **Test access**,
apply the change and explicitly request the CSV in a new chat. Then
[finish the trial](#6-end-the-trial).

For a saved key, open **Events**, refresh and filter by **MCP calls**. A failed file read
can appear under **Errors** as **Host reported an error**. Expand the
call and follow **Current permissions** to check the key's present rules.
That view cannot tell you what they were at the time of an older call.

Now uncheck **office.host** on the key and save. In a new chat explicitly
request `cat /office.host/workspace/transfers.csv` through MINSH. If the
agent sends the command, the server rejects it under **Denied**. An agent
that stops after listing hosts makes no such read request.

Open [Events → Shell diagnostics](guide.md#shell-diagnostics) to compare
where calls stopped. Removing a host can stop a call at the router. A
client can reject a read even when the host remains assigned. Playground
and external MCP calls have separate counts.

To try the same controls on an existing MCP service, use the separate
[tool permissions check](guide.md#check-a-discovered-tool) on a test host.

## 6. End the trial

Clear the Playground chat and test access, or revoke the test key. Choose **Hosts → Revoke** on each test host.
This closes its connection for every key. Stop the foreground clients
with Ctrl+C if still running. Remove only the two temporary profiles you
created, including their private credentials. To stop the trial server,
run `docker compose stop server` in its project directory. This keeps
the server database.

[Report a problem with fictional data](../README.md#feedback) · [User guide](guide.md)
