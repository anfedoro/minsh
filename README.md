# MINSH — Machine Intelligence Shell

MINSH gives your AI agent **one MCP endpoint** for files and services across
your machines. The agent sees a directory tree and uses one tool, `minsh`,
to explore it, read files and call other MCP tools.

You host the server yourself, or your organization runs it for your team.
The owner or administrator chooses which hosts each API key can reach.
Each host's local configuration controls which folders and tools it shares.

[Start a server](#start-a-server) · [Install a client](#install-the-client) · [Connect a chat](#connect-a-chat)

## Demo · Did we already pay this invoice?

> Northline says we haven’t paid. I thought we had. Can you check and draft
> a reply? Don’t send it.

The answer is split across three machines. Watch the agent follow the invoice
number from an email on a laptop to a scanned PDF on a file server. The scan
reveals a different identifier that the bank needs to find the transfer.

![An agent follows a payment reminder through mail, a scanned invoice, the CRM and the bank using one MINSH endpoint.](docs/payment-check.gif)

[Download the 63-second video (MP4, 1080p)](https://raw.githubusercontent.com/anfedoro/minsh/main/docs/payment-check.mp4)

Follow the commands in the lower left. The agent uses `find` to locate the
PDF, then calls `/nas.host/ocr.mcp/bin/read` to extract the payment reference.
On `office.host`, two MCP connectors reach the cloud CRM and the bank.
The CRM still shows an open invoice. The bank shows one failed attempt and
one settled payment. The agent drafts a reply and leaves it for you to send.

*This replay uses 15 recorded MINSH calls from a development build. The
scenario and data are fictional, the cloud APIs are simulated, and the chat
was written for the demo.*

## One endpoint, multiple hosts

Each host opens an outbound WebSocket connection to the server. Requests and
results travel in both directions over that connection. The hosts need no
inbound ports or SSH access.

```mermaid
flowchart TB
    chat(["Chat or AI agent"]) <-->|"MCP over HTTPS"| server["MINSH Server<br/>minsh.example.org"]
    server <-->|WSS| dev
    server <-->|WSS| nas
    subgraph development[" "]
        dev["devhost.host<br/>MINSH Client"]
        dev -->|"Read only"| projects[("projects")]
        dev -->|stdio| code["Codebase MCP"]
    end
    subgraph storage[" "]
        nas["nas.host<br/>MINSH Client"]
        nas -->|"Read only"| docs[("documents")]
        nas -->|"Read only"| photos[("photos")]
    end
    classDef gateway fill:#08695d,stroke:#065349,color:#fff
    classDef client fill:#ddf4ef,stroke:#338679,color:#123f39
    classDef resource fill:#edf3fc,stroke:#7395bc,color:#153353
    class server gateway
    class dev,nas client
    class chat,projects,docs,photos,code resource
    style development fill:transparent,stroke:#819796,stroke-dasharray:5 4
    style storage fill:transparent,stroke:#819796,stroke-dasharray:5 4
```

The server checks the chat's API key and routes each command to an assigned
host. The client on that host checks local permissions, reads files and
calls allowed MCP tools. A pipeline runs on one host, so only its final
result crosses the tunnel.

## What the agent sees

Each machine appears as a directory. Shared folders contain real files.
A service exposes its allowed tools under `bin/`.

```text
/
├── devhost.host/
│   ├── projects/             Read-only files
│   │   └── manual.pdf
│   └── codebase.mcp/         MCP service
│       ├── AGENTS.md         Service guide
│       └── bin/
│           └── search_graph  Callable tool
└── nas.host/
    ├── documents/
    └── photos/
```

A key assigned only to `devhost.host` cannot see `nas.host`. MINSH never
runs programs from shared directories. [Review access controls](SECURITY.md)
before sharing files or connecting a service.

## Start a server

On a Linux x64 server with Docker Compose, download and verify
[MINSH 0.1.0](https://github.com/anfedoro/minsh/releases/tag/v0.1.0).

```sh
mkdir minsh-personal && cd minsh-personal
curl -fLO https://github.com/anfedoro/minsh/releases/download/v0.1.0/minsh-server.tar.gz
echo '3f336f0fd7aab8c15b52d84f58e6b915b29a4959518b8b75fec34de2f573bfd9  minsh-server.tar.gz' | sha256sum -c - &&
  tar -xzf minsh-server.tar.gz && sh load-server.sh && cp server.env.example .env
```

For remote access, point your HTTPS reverse proxy at `127.0.0.1:3600`,
enable WebSocket upgrades and set `MINSH_PUBLIC_BASE_URL` in `.env` to
your HTTPS origin. For a local trial, keep `http://localhost:3600`.

```sh
docker compose run --rm admin init
docker compose up -d server
```

Save the recovery passphrase offline. Open the one-time link in the
terminal output to register your passkey. Return to `/admin` to sign in.

## Install the client

On each machine you want to connect, open a terminal as your regular user.
The same [installer](https://raw.githubusercontent.com/anfedoro/minsh/main/install)
selects the x64 or ARM64 binary, checks its SHA-256 and starts setup.
Existing installations and profiles are preserved.

**Linux or macOS**

```sh
script=$(curl -fsSL https://raw.githubusercontent.com/anfedoro/minsh/main/install) && sh -c "$script"
```

**Windows PowerShell**

```powershell
& ([scriptblock]::Create((Invoke-RestMethod https://raw.githubusercontent.com/anfedoro/minsh/main/install)))
```

Enter your server URL and choose a folder to share read-only. In the
owner console, open **Hosts**, enter the eight-digit code and approve
the machine. Keep the terminal open while using the client.

<details>
<summary>Host registration in the owner console</summary>

![Two connected machines and the host approval form](docs/hosts.png)

</details>

## Connect a chat

In **API keys**, select the hosts for this chat and create a key.
Copy it now. MINSH shows it once.

In Open WebUI or another MCP client, add a **Streamable HTTP** server.
Use the endpoint shown in the console, such as `https://minsh.example.org/`,
and paste the key into the **Bearer token** field.

<details>
<summary>Grant Open WebUI access to one host</summary>

![API key form with only devhost.host selected](docs/api-key.png)

</details>

## Try it

> List my connected hosts. Find the manual on my development machine
> and show me page two.

The assistant can do this with a single MCP tool, `minsh`. Each call
takes a command. The commands for this example use the folder names shown above.

```text
ls /
ls /devhost.host
find /devhost.host/projects -name '*.pdf'
cat /devhost.host/projects/manual.pdf --pages 2 --format image
```

[User guide](docs/guide.md) · [Signed downloads](docs/maintainers.md#standalone-clients) · [Changelog](CHANGELOG.md) · [Apache 2.0](LICENSE) · [Notices](NOTICE)
