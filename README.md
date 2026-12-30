# MINSH — Machine Intelligence Shell

MINSH gives your AI agent **one virtual command line across your machines**.
It can use `ls` to discover an MCP service, read `--help` to learn what a tool
expects, and run it by path. Every command goes through one MCP tool, `minsh`,
at a single self-hosted endpoint.

You run the server yourself, or an administrator runs it for your team.
You choose which hosts, folders and tools each API key can reach.
Each host controls what it shares.

For example, the agent can read an invoice on one machine and look up its
payment reference on another. Both commands use the same connection.

```text
ls /nas.host/workspace/invoices/2026
/office.host/bank.mcp/bin/payments --reference NP-0927
```

**[Quick start · Check a payment on two hosts](docs/quick-start.md)**

Try it on one Linux machine with two small files. Then take away access to
one file and see what the agent can still verify.

[Playground](#try-playground) · [What the agent sees](#what-the-agent-sees) · [Start a server](#start-a-server) · [Install a client](#install-the-client) · [Connect a chat](#connect-a-chat)

## Demo · Did we already pay this invoice?

> Northline says we haven’t paid. I thought we had. Can you check and draft
> a reply? Don’t send it.

The supplier’s email gives an invoice number. The bank needs a payment
reference. A scanned PDF on the file server connects the two.

![An agent follows a payment reminder through mail, a scanned invoice, the CRM and the bank using one MINSH endpoint.](docs/payment-check.gif)

**The demo replays a real end-to-end MINSH session.** Codex sent 15 commands
through a single MINSH endpoint running a development build. MINSH clients
on three containerized hosts called their local MCP services and returned
the results to the agent through that same endpoint.

The demo uses fictional data and simulated CRM and bank APIs. We wrote the
on-screen dialogue to illustrate the recorded calls and results.

## What the agent sees

**The agent finds files and tools in the same directory tree.**
Each `.host` is a connected machine. Inside it, shared folders sit alongside
`.mcp` services. Each service lists its available commands under `bin/`.

Here are the paths the agent discovers during the demo.

```text
/
├── laptop.host/
│   └── mail.mcp/bin/search                 Search the inbox
├── nas.host/
│   ├── workspace/invoices/2026/
│   │   └── INV-1048.pdf                    Scanned invoice
│   └── ocr.mcp/bin/read                    Read text from a scan
└── office.host/
    ├── crm.mcp/bin/invoice                 Look up a supplier invoice
    └── bank.mcp/bin/payments               Check outgoing transfers
```

Each line starting with `>` below is one command the agent sends to
`minsh`. The replies are shortened for readability. The MINSH client
interprets these commands without opening a system shell.

### 1. Which invoice does Northline mean?

The agent starts with only a supplier name. It lists the hosts, finds the
mail service on the laptop, and searches the inbox.

```text
> ls /
/laptop.host/    /nas.host/    /office.host/

> ls /laptop.host
/laptop.host/mail.mcp/    /laptop.host/workspace/

> ls /laptop.host/mail.mcp/bin
/laptop.host/mail.mcp/bin/search    # Search sender and subject

> /laptop.host/mail.mcp/bin/search --query Northline
From: Anna at Northline Print
Subject: Payment reminder for INV-1048
Hi, we still show EUR 480 outstanding for the workshop booklets.
Could you check? Thanks, Anna
```

### 2. Where is the original invoice?

The agent uses `INV-1048` from the subject to search the file server.
Alongside the archive it finds an optical character recognition (OCR) service.

```text
> ls /nas.host
/nas.host/ocr.mcp/    /nas.host/workspace/

> find /nas.host/workspace -name '*INV-1048*'
/nas.host/workspace/invoices/2026/INV-1048.pdf
```

### 3. What payment reference is on the scan?

The agent asks the OCR tool how to use it. It also checks which services
are available on the office machine for the next step.

```text
> ls /nas.host/ocr.mcp/bin
/nas.host/ocr.mcp/bin/read    # Read a scanned invoice by filename

> /nas.host/ocr.mcp/bin/read --help
--file  string  required

> ls /office.host
/office.host/bank.mcp/    /office.host/crm.mcp/

> /nas.host/ocr.mcp/bin/read --file INV-1048.pdf
Northline Print
Invoice INV-1048
Total due: EUR 480.00
Payment reference: NP-0927
```

The client on `nas.host` translates `--file INV-1048.pdf` into
`{"file":"INV-1048.pdf"}` and calls the OCR tool. The agent now has two
identifiers for the same bill.

### 4. What does the accounting system say?

Both connectors run on `office.host`. The CRM accepts the invoice number
from the email. The bank uses the payment reference from the scan.

```text
> ls /office.host/crm.mcp/bin
/office.host/crm.mcp/bin/invoice    # Look up an invoice by number

> ls /office.host/bank.mcp/bin
/office.host/bank.mcp/bin/payments  # Find transfers by payment reference

> /office.host/crm.mcp/bin/invoice --number INV-1048
Northline Print    INV-1048    EUR 480.00    open
```

### 5. Did the transfer go through?

The CRM still shows an open invoice. The agent checks the bank directly
using `NP-0927`.

```text
> /office.host/bank.mcp/bin/payments --help
--reference  string  required

> /office.host/bank.mcp/bin/payments --reference NP-0927
2026-05-11    TX-8032    Northline Print    EUR 480.00    failed
2026-05-12    TX-8041    Northline Print    EUR 480.00    settled
```

**One payment settled.** The first attempt failed, and the second went
through on 12 May. The records don’t explain why the CRM still shows the
invoice as open. The agent leaves this draft for the user to review.

> **Re: Payment reminder for INV-1048**
>
> Hi Anna, our bank shows €480 settled on 12 May. Could you match the
> payment to this invoice using reference NP-0927? Thanks!

## Try Playground

After you [start the server](#start-a-server) and [connect a host](#install-the-client),
open **Tools → Playground** in the owner console. Pick a model, choose the
folders and tools it may use under **Test access**, and ask a question.
The built-in agent works without a MINSH API key. Your model provider may
require its own key and receives the prompt and tool results.

![Playground checks a fictional invoice against a bank export on a second host. The request log shows the matching transfers.](docs/playground.png)

Select a call in the chat to see where it went and what came back.
The [two-host exercise](docs/quick-start.md#playground-option) uses fictional files.
**Tool calls are real.** Start with read-only access. Reloading the page
resets test permissions, even when the conversation is still visible.

[Connect a model, review access and export a run](docs/guide.md#playground)

## One endpoint, multiple hosts

The agent connects to the MINSH server. Each host opens an outbound
WebSocket connection to that server. No host needs an inbound port or SSH
access. A connector can reach a cloud service from the machine where it runs.

```mermaid
flowchart TB
    agent(["AI agent"]) <-->|"MCP over HTTPS"| server["Self-hosted MINSH server"]
    server <-->|WSS| laptop["laptop.host"]
    server <-->|WSS| nas["nas.host"]
    server <-->|WSS| office["office.host"]
    laptop --> mail["mail.mcp"]
    mail --> inbox[("Mailbox")]
    nas --> files[("Invoice archive")]
    nas --> ocr["ocr.mcp"]
    ocr --> files
    office --> crm["crm.mcp"]
    office --> bank["bank.mcp"]
    crm --> records["Cloud CRM"]
    bank --> transfers["Bank API"]
    classDef gateway fill:#08695d,stroke:#065349,color:#fff
    classDef client fill:#ddf4ef,stroke:#338679,color:#123f39
    classDef resource fill:#edf3fc,stroke:#7395bc,color:#153353
    class server gateway
    class laptop,nas,office client
    class agent,mail,ocr,crm,bank resource
```

The server checks the API key before routing each command. A key assigned
only to `nas.host` can see the invoice archive and OCR tool in this demo,
but cannot reach the mailbox, CRM or bank. The client enforces local
permissions and never runs programs from shared directories.
[Review access controls](SECURITY.md) before sharing files or connecting a service.

## Start a server

Use Docker Compose on Linux x86-64. Choose one installation method.

**From GitHub Container Registry** · For releases with a public
[`minsh-server` image](https://github.com/anfedoro/minsh/pkgs/container/minsh-server),
download just the Compose file and pull the image. No source checkout or build is required.

```sh
mkdir minsh-personal && cd minsh-personal
curl -fsSLo compose.yaml https://raw.githubusercontent.com/anfedoro/minsh/main/compose.yaml
printf '%s\n' 'COMPOSE_PROJECT_NAME=minsh-personal' 'MINSH_PUBLIC_BASE_URL=http://localhost:3600' > .env
docker compose pull server
```

Compose defaults to `ghcr.io/anfedoro/minsh-server:latest`. To pin a release,
set `MINSH_IMAGE` in `.env` to a published version or digest before pulling.

**Offline** · [MINSH 0.4.0](https://github.com/anfedoro/minsh/releases/tag/v0.4.0)
includes the image and a standalone Compose file. Download the archive on a
connected machine and transfer it to the server if needed.

```sh
mkdir minsh-personal && cd minsh-personal
curl -fLO https://github.com/anfedoro/minsh/releases/download/v0.4.0/minsh-server.tar.gz
echo '1e71d11716bf2dbbeebfd1a0be506849eed1349759b5bcbb6b38d1609c71ac14  minsh-server.tar.gz' | sha256sum -c - &&
  tar -xzf minsh-server.tar.gz && sh load-server.sh && cp server.env.example .env
```

**First start** · For remote access, point your HTTPS reverse proxy at `127.0.0.1:3600`,
enable WebSocket upgrades and set `MINSH_PUBLIC_BASE_URL` in `.env` to
your HTTPS origin. For a local trial, keep `http://localhost:3600`.
Use an interactive terminal on the server. Wait for it to be healthy
before opening the setup link.

```sh
docker compose run --rm --pull never admin init
docker compose up -d --wait --pull never server
```

Save the recovery passphrase offline. Open the private link printed by
`admin init` within ten minutes to register your passkey. Return to
`/admin` to sign in. Keep the same hostname.

## Install the client

On each machine you want to connect, open a terminal as your regular user.
The same [installer](https://raw.githubusercontent.com/anfedoro/minsh/main/install)
selects the x64 or ARM64 binary, checks its SHA-256 and starts setup.
For an existing installation, follow the [update steps](docs/guide.md#update-or-remove-a-packaged-client).

**Linux or macOS**

```sh
script=$(curl -fsSL https://raw.githubusercontent.com/anfedoro/minsh/main/install) && sh -c "$script"
```

**Windows PowerShell**

```powershell
& ([scriptblock]::Create((Invoke-RestMethod https://raw.githubusercontent.com/anfedoro/minsh/main/install)))
```

Enter the server origin (for example `https://minsh.example.org`, without
`/mcp`) and choose a dedicated folder to share read-only. Type `y` to save.
In **Hosts**, enter the eight-digit code, choose **Review host** and verify
the name before authorizing. Keep the terminal open until you finish.

Already have a local MCP service? [Discover its tools](docs/guide.md#discover-tools-in-the-console)
and grant them individually, or choose **Trust this MCP** for one key on one
host. MINSH uses the provider’s safety hints to suggest **Allow**, **Ask**
or **Deny**. Switching to **Custom access** keeps the current defaults
in view. Upgrading alone grants no additional access.

<details>
<summary>See how an invoice service gets its default permissions</summary>

![Lookup is allowed, adding a note requires confirmation, deletion and unclassified export are denied](docs/service-defaults.png)

</details>

<details>
<summary>See the two connected hosts from the quick start</summary>

![Two online clients, each sharing a workspace folder](docs/hosts.png)

</details>

## Connect a chat

In **API & Permissions**, select the hosts for this chat and create a key.
Optionally enter an **Agent name** to identify it on the access map.
Use a separate key per agent so you can trace calls, change permissions
and revoke access independently. Agents sharing a key appear as one.
Use [Custom access](docs/guide.md#choose-what-a-key-can-use)
to grant only the needed folders and tools.
Copy it now. MINSH shows it once.

In Open WebUI or another MCP client, add a **Streamable HTTP** server.
Use the endpoint shown in the console, such as `https://minsh.example.org/mcp`,
and paste the key into the **Bearer token** field.

<details>
<summary>See the limited key used in the quick start</summary>

![Invoice check grants List, Read and Search on two workspaces](docs/api-key.png)

</details>

Open **Access map**, select that key and turn on **Tracing** to follow
requests while you ask a question. To inspect an earlier call, use
**Events → Show on map**. [Temporary logging](docs/guide.md#inspect-a-request)
can capture commands and responses for one key and host.
To find recurring problems without recording command text, open
[Events → Shell diagnostics](docs/guide.md#shell-diagnostics). It shows
how often a command failed and where it stopped.

To disconnect just this chat from a host, uncheck the
host on its key and save. **Hosts → Revoke** disconnects it for everyone.

## Try it

Start with a question that works with your own host names.

> List my connected hosts. Show me which folders and MCP services each
> host shares. Pick one tool and explain its arguments without running it.

Using the demo’s file server, the agent would send these commands.

```text
ls /
ls /nas.host
ls /nas.host/ocr.mcp/bin
/nas.host/ocr.mcp/bin/read --help
```

On a host sharing a project folder, the agent can compare release notes.
With MINSH 0.4.1 on both ends it can also search several folders in one call.

```sh
ls /nas.host/projects/east /nas.host/projects/west
cat /nas.host/projects/*/CHANGELOG.md
grep -Rin --include='*.md' 'upgrade' /nas.host/projects/east /nas.host/projects/west
```

Each path has its own permission check. Use a separate command per host.
[Shell examples and limits](docs/guide.md#shell-guide)

## Feedback

[Open an issue](https://github.com/anfedoro/minsh/issues/new) with your OS,
client and server versions, the step that failed, and what you expected and
observed using fictional data. Omit keys, setup links, codes, logs and chat
exports. For security concerns, follow [private reporting](SECURITY.md#reporting-a-security-issue).

[User guide](docs/guide.md) · [Signed downloads](docs/maintainers.md#standalone-clients) · [Changelog](CHANGELOG.md) · [Apache 2.0](LICENSE) · [Notices](NOTICE)
