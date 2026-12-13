# MINSH — Machine Intelligence Shell

MINSH gives your AI assistant one MCP tool to explore files and use services
across your machines. Run the server yourself, connect a client on each host,
and choose what each chat can reach.

Read the [security and access guide](SECURITY.md) before sharing a host.
See the [changelog](CHANGELOG.md) for changes that affect existing installations.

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

With both hosts assigned to its key, a chat can explore this virtual tree.
Use absolute paths so each command works independently.

```text
/
├── AGENTS.md                       Shell guide
├── devhost.host/
│   ├── projects/                   Read-only directory
│   │   ├── main.go
│   │   └── manual.pdf
│   ├── codebase.mcp/               Local MCP service
│   │   ├── AGENTS.md               Service guide
│   │   └── bin/
│   │       ├── search_graph        Allowed tool
│   │       └── get_code_snippet    Allowed tool
│   └── proc/                       Jobs for this API key
└── nas.host/
    ├── documents/
    │   └── invoice.pdf
    └── photos/
        └── lake.jpg
```

This example shows selected entries. A key assigned only to `nas.host`
cannot list or access `devhost.host`. Files such as `main.go` are never
executable through MINSH. Only the tools exposed by a configured MCP
service can be called by path.

## Start here

MINSH 0.1.0 targets Linux x86-64. The macOS arm64 client is experimental.

1. [Start a server](#offline-docker-compose-package-linux-x86-64) or
   [build from source](#docker-compose-from-source). Register your owner passkey.
2. [Install a client](#install-the-client) on a host and share a test directory.
3. Approve the host in the console, then [connect a chat](#connect-a-chat)
   using a dedicated API key with access to that host.

For example, ask the agent to list your hosts and find PDFs in a shared
directory. The agent calls one MCP tool, `minsh`, with commands like these.
Replace `devhost.host` and `projects` with names from the listings.

```text
ls /
ls /devhost.host
find /devhost.host/projects -name '*.pdf'
cat /devhost.host/projects/manual.pdf --pages 2 --format image
/devhost.host/codebase.mcp/bin/search_graph --help
cat /nas.host/photos/lake.jpg
```

You can also [use the client locally](#local-and-remote-modes) without a server.

## License

Copyright 2026 MINSH contributors. MINSH is licensed under the
[Apache License, Version 2.0](LICENSE). See [NOTICE](NOTICE) and the
[client notices](client/cmd/minsh-client/licenses.txt), also available
offline with `minsh --licenses`. Third-party components retain their own licenses.
The client uses PDFium. This software is based in part on the work of the
Independent JPEG Group and the [FreeType Team](https://freetype.org/).

## Server installation

Choose **one** installation method. Use a new database for MINSH. Existing
MCP Mux installations keep their own data. Pair hosts again and create
new keys. Run one server process per SQLite database.

For a remote installation, use a dedicated HTTPS origin, for example
`https://minsh.example.org`. Set `MINSH_PUBLIC_BASE_URL` to that exact origin
before initialization. Keep the hostname stable for passkeys. Configure
your reverse proxy for WebSocket upgrades and streaming HTTP, preserve Host
and Origin, disable response buffering and caching, and keep the origin
port private. The server verifies credentials independently of the proxy.
It ignores forwarded client addresses. Rate limits use the direct peer.
HTTP request bodies are limited to 512 KiB. Commands are limited to
64 KiB, including arguments and filters.
Keep request bodies, cookies and authorization headers out of logs.
For each routed `minsh` invocation the server emits a `minsh_request`
event with a request ID, a fixed outcome category and elapsed milliseconds.
The ID is the first 32 hex digits of the SHA-256 digest of the random
request frame ID. The event excludes the command, host, caller and response.

For local development use `http://localhost:3600`. Use a current browser
with support for discoverable passkeys and WebAuthn JSON methods.

### Offline Docker Compose package (Linux x86-64)

Use the server archive supplied by your trusted maintainer. The target
needs Docker with Compose and `sha256sum`. It needs no registry access,
Python, Git or source checkout. Verify the archive against the SHA-256
received through an independent trusted channel **before extracting it**.
If you have the maintainer's signing key on a trusted workstation,
[verify the signed distribution](#signed-distributions) there first.
The example assumes the archive is called `minsh-server.tar.gz`.

```sh
sha256sum minsh-server.tar.gz
```

After confirming the digest, open a fresh directory. Loading the image
does not start any services. The loader checks the bundled files and
refuses to replace a different local image with the same tag.

```sh
mkdir minsh-personal && cd minsh-personal
tar -xzf ../minsh-server.tar.gz
sh load-server.sh
cp server.env.example .env
```

Edit `.env` before initialization. Use a unique Compose project name and
keep it stable across updates so Compose uses the same state volume.
The defaults serve `http://localhost:3600` on loopback. For a reverse
proxy on this host, change `MINSH_PUBLIC_BASE_URL` to your public HTTPS
origin and keep `MINSH_BIND_ADDRESS=127.0.0.1`. For a proxy on another
host, choose a reachable private bind address and restrict the port to
that proxy. `MINSH_PORT` is the published host port. The container listens
on port 3600. Review any exported variables overriding `.env`.

The server and offline admin commands run as UID and GID 10001. Both
Compose files drop all Linux capabilities, disable privilege escalation
and mount the root filesystem read-only. Keep the state volume writable
by this user. The release packager also checks the image's default user.

```sh
docker compose run --rm admin init
docker compose up -d server
docker compose ps
```

Keep the recovery phrase offline. Open the one-time link from the
terminal in your browser to register the owner. For an update, stop
the server and create a private SQLite backup with an unused filename.

```sh
docker compose stop server
docker compose run --rm --entrypoint python admin /opt/minsh/check-upgrade.py --backup /var/lib/minsh/before-upgrade.db
docker compose cp server:/var/lib/minsh/before-upgrade.db ./before-upgrade.db
```

Keep the exported backup in protected storage outside this volume. Load
the verified new package in a fresh directory, copy the existing `.env`
and run `docker compose up -d server`. Skip `init` on updates. Retain the
previous package for compatible rollbacks. See [upgrade notes](#upgrade-from-earlier-minsh-builds).
Never delete the state volume during an update.

### Restore an offline backup

For a compatible version rollback, keep the current database so later
revocations survive. Use `restore` only if you must recover from a trusted
standalone backup. A snapshot cannot tell you which credentials were
revoked after it was taken. Restoring it invalidates **all** old passkeys,
sessions, API keys, host tokens and pending approvals before the database
becomes available. It keeps the owner, host records and usage history
from the snapshot.

Stop the original server. Keep its volume intact. In a separate package
directory, load the verified image, set the original public URL and
choose a **new, unused** `COMPOSE_PROJECT_NAME` in `.env`. Check for a
shell override. Leave the new server stopped. From a private terminal,
stage the backup as the container user and enter the recovery passphrase
when prompted.

```sh
docker compose run --rm -T --entrypoint sh admin -c 'umask 077; set -C; cat > /var/lib/minsh/restore.db' < ./before-upgrade.db
docker compose run --rm admin restore --backup /var/lib/minsh/restore.db
```

Only continue after the restore command prints a one-time owner link.
Keep the original offline backup. Remove the staging copy from the new
volume and start the restored server.

```sh
docker compose run --rm -T --entrypoint unlink admin /var/lib/minsh/restore.db
docker compose up -d server
```

Open the link within ten minutes and register a new passkey. If the
link expires, use `recover` to replace it. Review and re-pair trusted
hosts, then issue new API keys and assign their hosts. Never start a
server directly on the unprocessed backup.

### Docker Compose from source

Run from the repository root in an interactive terminal. Use a dedicated
Compose project and keep its state volume. Set the public origin in the
project's `.env` or export it in your shell. Shell values take precedence.
`MINSH_HOST` sets the listener inside the container. Keep it at `0.0.0.0`
for Docker forwarding. Compose publishes `MINSH_PORT` (default 3600) on
all host interfaces. Restrict inbound traffic to the trusted reverse proxy.

```sh
export MINSH_PUBLIC_BASE_URL=https://minsh.example.org
docker compose build server
docker compose run --rm admin init
docker compose up -d server
docker compose ps
```

Persist the public origin in the deployment's environment for future
commands. The admin container shares the database, has no network access
and uses no Docker log driver. The server runs as UID 10001.
SQLite lives in the `state` volume at `/var/lib/minsh/minsh.db`.

### Linux system service

The installer needs systemd, a system-wide `uv` in root's PATH, and a
trusted source checkout. It installs the locked Python environment under
`/opt/minsh`, creates a dedicated user, and installs the unit and admin CLI.
Set the origin in `/etc/minsh/server.env` before running init.

```sh
sudo ./deploy/install-linux.sh
sudoedit /etc/minsh/server.env
sudo minsh-admin init
sudo systemctl enable --now minsh-server
systemctl status minsh-server
```

The service binds to loopback by default. Keep `/var/lib/minsh` private.
For updates, stop the service, back up the database, rerun the installer
and start the service. Existing configuration and state are retained.

### Local development

```sh
uv sync --locked
MINSH_HOST=127.0.0.1 uv run minsh-server --init
```

This initializes and starts the server in the foreground. For later starts
use `MINSH_HOST=127.0.0.1 uv run minsh-server start`. The default database
is `minsh.db` in the working directory. Use `MINSH_DB` for another location.
See [.env.example](.env.example) for settings. Check `GET /health` for
readiness. The MCP endpoint at `/` requires a bearer key and returns 401
without one.

## First sign-in and recovery

**Save the recovery passphrase offline.** The interactive `init` command
prints it once along with a private ten-minute URL. Open the link after the
server starts, name your passkey and select **Create passkey**. Previewing
the link does not consume it. Opening the public admin page alone cannot
create an owner. The server stores only digests of the passphrase and link.

Return to `/admin` for normal sign-in. Sessions last 12 hours. Under
**Passkeys**, name your backup and select **Confirm current passkey**.
Sign in with an existing MINSH passkey. Once the console confirms the
owner, select **Create new passkey** and choose the new device or security
key. Test sign-in in a separate browser window before removing any passkey.
Removal also requires fresh verification. Keep access to the console and state directory separate
from the data and services exposed to chats.

Run administrative commands in a private terminal. Use `sudo minsh-admin`
for Linux, `docker compose run --rm admin` for Compose or
`uv run minsh-server` for development. Append the operation below.

| Operation | When to use it |
| --- | --- |
| `init` | First installation, with the server stopped. Refuses an initialized database. |
| `setup` | Replace an expired first-use link before the owner exists. Requires the passphrase. |
| `recover --reason lost` | Lost passkey without suspected compromise. Keep existing API keys and host connections. |
| `recover` | Suspected compromise or unknown cause. Revoke API keys, pending enrollments and tunnel access. Review and reconnect trusted hosts. |
| `restore --backup FILE` | Restore a private offline backup to a new, empty database path. Requires the backup's recovery phrase. All old access is invalidated. |
| `init --wipe` | Last resort with the server stopped. Type `ERASE` to destroy all installation data, including jobs and device registrations, and initialize a new owner. |

Both recovery modes require the offline passphrase via a hidden prompt.
Once verified, all previous passkeys and console sessions are immediately
invalid. Recovery issues a fresh registration link for the same owner.
The lock survives restarts and link expiry. Repeat the same recovery command
to replace an expired link. Revoked credentials stop working immediately.
The server checks for console-triggered socket closures every second.
If you lose every passkey and the recovery phrase, only a full reset remains.

## Install the client

### New host

Run the install command supplied by your trusted release maintainer in
an interactive terminal as the user who will own the client. It requires
`curl` and either `sha256sum` or `shasum`. No checkout, Go toolchain or
administrator privileges are required. The command pins the installer
and manifest before executing the installer or accepting a binary.
The installer selects Linux x86-64 or macOS Apple silicon. Only the Linux
build has been tested on its target platform.

There is no public download URL yet. For an offline installation, get
`install-client.sh`, the matching binary and `SHA256SUMS` from the same
trusted build. Keep all three together and run this in the package directory.

```sh
sh ./install-client.sh --setup
```

The installer checks the binary against the manifest and installs it at
`~/.local/bin/minsh`. It preserves existing installations and profiles.
Enter the server URL, device name and description. Leave the directory
blank to share no files. The optional supervisor and local MCP service
are off by default. Review the resolved folder, exclusions, permissions
and allowed MCP tools. Pressing Enter at the final prompt cancels setup
without writing your configuration. Confirm with `y` to save.
Review the eight-digit code and host name under
**Hosts** in the owner console and approve the connection. Assign this
host to a chat key under **API keys**.

The client runs in the foreground. Stop it with Ctrl-C before switching
to automatic startup with `~/.local/bin/minsh service install` and
`~/.local/bin/minsh service start`. If interrupted after installation,
resume with `init` only if no configuration was saved, `login` if approval
is pending, or `run` after enrollment. Use the installed binary by its
full path if it is outside your PATH.

### Manual installation or a second profile

From the source checkout, provide the absolute path to a verified binary.
For a source build, omit the argument and use Go 1.26.5 or later.

```sh
./deploy/install-client.sh "$PWD/minsh-linux-amd64"
export PATH="$HOME/.local/bin:$PATH"
minsh init
```

The installer refuses to overwrite an existing `minsh`. To test alongside a
previous installation, set `MINSH_BIN_DIR` to a new directory and use a
separate profile. Always run the selected binary by its absolute path while
testing. The example creates a fresh, empty read-only workspace.

```sh
profile="$HOME/.local/share/minsh-pilot"
mkdir -p "$profile/demo"
MINSH_BIN_DIR="$profile/bin" ./deploy/install-client.sh
"$profile/bin/minsh" --config "$profile/config/config.toml" --state-dir "$profile/state" \
  init --non-interactive --endpoint https://minsh.example.org --device-name devhost \
  --share "$profile/demo"
"$profile/bin/minsh" --config "$profile/config/config.toml" --state-dir "$profile/state" stdio
```

For the default profile, `minsh init` prompts for the endpoint, device
name, an optional read-only directory and an optional MCP service. Omit
`--share` in noninteractive mode to share no files. For local-only use, omit `--endpoint` with `--non-interactive`.
To include one stdio service in this mode, add `--add-service --service-id NAME
--service-command /path/to/executable` and repeat `--allow-tool NAME` for
each permitted tool. The wizard names a
shared folder `workspace`. It never grants access to the whole machine.
Prefer a dedicated directory. When sharing your home, the wizard excludes
hidden paths, Library and common private files. Review your actual files
and exclusions before assigning a chat key. An exclusion list cannot
identify every secret. Never share credentials, the server database,
admin console files or directories with private keys.

### Update or remove a packaged client

For the default installation, run the **stage** command for the new
release or run `sh ./install-client.sh --stage` from its trusted package
directory. Leave `MINSH_BIN_DIR` unset. This writes only
`~/.local/bin/next/minsh` and leaves the current executable in place.
Check the version and validate your existing profile before switching.
Stop the foreground client or run `~/.local/bin/minsh service stop` first.
Wait for outstanding jobs to finish before stopping.

```sh
(
  set -eu
  cd "$HOME/.local/bin"
  ./next/minsh --version
  ./next/minsh config validate
  test -f minsh && test ! -L minsh || exit 1
  test ! -e minsh.previous && test ! -L minsh.previous || exit 1
  ln minsh minsh.previous
  mv next/minsh minsh
)
```

For a managed Linux service, run `minsh service install` again with the
same profile to refresh the restart policy after upgrading the binary.
Start the client again using `minsh run` or `minsh service start`. Check
`minsh doctor` and the Hosts tab. To roll back a compatible client,
stop it, run `(cd "$HOME/.local/bin" && mv minsh.previous minsh)`
and restart. Archive the previous binary before the next update.
These steps preserve your profile and enrollment. Do not repeat `init`.

To remove the client, revoke the host in the console. Stop the foreground
process or stop and uninstall the user service with `minsh service stop`
and `minsh service uninstall`. Remove the selected client executable and
any staged or backup copies. Configuration and state remain in the
directories below until you remove them separately.

## Client configuration

Use `~/.config/minsh/config.toml` on Linux or set `--config FILE` and
`--state-dir DIRECTORY` before the subcommand. Use private directories
(mode 0700) and a private file (0600). The default Linux state directory is
`~/.local/state/minsh`. On macOS, the default root for both is
`~/Library/Application Support/minsh`. Keep the device credentials on
their original host. Never copy them into the TOML file.

```toml
[server]
endpoint = "https://minsh.example.org"

[device]
name = "devhost"
description = "Development host"

[policy]
default = "deny"

[[mounts]]
name = "projects"
type = "filesystem"
path = "/srv/projects"
permissions = ["list", "read", "search", "image", "pdf"]
exclude = ["**/.env", "**/.env.*", "**/*.key", "**/.git/**"]

[[mounts]]
name = "codebase"
type = "mcp"
command = ["/opt/mcp/codebase-memory-mcp"]
allow_tools = ["search_graph", "get_code_snippet"]

[supervisor]
enabled = false
```

Choose existing canonical directories and absolute executable paths.
Filesystem mounts cannot overlap. A parent of the client config or state
is accepted only when the entire top-level subtree leading to each private
path is excluded. For example, `**/.*` hides both `.config` and `.local`
under a Linux home. Hiding only the credentials file is insufficient.
Patterns match path components, with `**` matching zero or more components.
An excluded directory hides its entire subtree. The reader rejects symbolic
links and multiply linked regular files. Search requires read access to
return text. Reads of images and PDFs have separate permissions. The
optional supervisor publishes its read-only policy tools only.

**Files in a filesystem mount cannot be run as MINSH commands.**
The OS execute bit, a `bin` directory and a `.mcp` suffix grant no execution
rights. A readable script stays a file. Only a tool in the current catalog
of a configured service can be called by path. The same rule applies to
pipelines and `nohup`. Filesystem mounts reject `exec` and `execute`.

A configured external service executes under the client's OS account.
Restrict that account separately. A tool can modify data even if the
filesystem mounts are read-only. An empty `allow_tools` grants no calls.
Use separate read-only service credentials where possible. New tools
stay unavailable until explicitly allowed.

Run `minsh config validate` and `minsh config show`. Restart the client
after changing its configuration. The running process stops accepting
commands when the policy changes. Restarting interrupts active jobs.
Old job results are bound to the policy under which they were produced.
Removing and regranting a host creates a new scope for jobs and cursors.
Changing access to another host preserves the original scope.
Revoking a host in **Hosts** removes its assignments from every API key.
When upgrading, the server also clears assignments left on hosts that
are still revoked. A temporary disconnect preserves the assignments.

## Local and remote modes

For standalone MCP, configure your application to run `minsh stdio`.
No server section or login is required. The same shell runs in remote mode.

```sh
minsh login
minsh run
```

After `login` prints a verification URL and eight-digit code, open
**Hosts** in the owner console. Enter the code, compare the host name and
approve. Wait for login to finish before starting the client. The private
device code and tunnel token are managed by the client.

For a user service on Linux or macOS, use `minsh service install` and
`minsh service start` instead of `minsh run`. Check `minsh service status`
and `minsh doctor`. Only one process should own a given job store.

On Linux, use a terminal in your own systemd user session. The installer
writes `$XDG_CONFIG_HOME/systemd/user/minsh.service` (by default
`~/.config/systemd/user/minsh.service`) and enables it for future logins.
It resolves relative profile paths at installation time. Use
`minsh service start` for the current session. A background service
that must remain available after logout needs a persistent user manager.

On temporary network loss, the client retries. If the gateway rejects
the tunnel credentials, the client exits with status 77 and the managed
Linux unit stops retrying. Check `minsh service status` and the configured
endpoint. To reconnect a revoked host, run `minsh login`, approve the
new code in **Hosts**, then run `minsh service start`. Assign the host
again to the intended keys in **API keys**. Previously issued job paths
and listing cursors stay invalid.

By default, `doctor` checks the executable for each external MCP mount
without starting it. Run `minsh doctor --providers` to start a separate
stdio process for each mount with allowed tools. The check initializes
each provider, lists its tools and verifies the allowed input schemas.
It never calls a tool. Provider startup can have side effects, so use
this option only with trusted commands that support a second instance.

## Connect a chat

Create a separate named key per integration under **API keys**. Select
the authorized hosts for that key. **A key with no hosts has no host
access.** Edit the selection later with **Save access**. Copy the secret
at creation. Configure Streamable HTTP at `/` or `/mcp` using
`Authorization: Bearer <key>`. An integration requiring OAuth cannot
connect directly. Revoking a key prevents all further MCP requests with
that key. Revoking a host closes its tunnel and requires new enrollment.

### Images in Open WebUI

For PDF scans and other images, use a model that supports image input
and enable **Vision** for that model in Open WebUI. When this capability
is off, [Open WebUI 0.14.0](https://github.com/open-webui/open-webui/blob/f8e9e6cef585b4bb83029d717ac4bef47ddb2a28/backend/open_webui/utils/middleware.py#L2234-L2247)
can display a tool image in the chat while sending only `[image]` in its
place to the model. Start a new chat after changing the setting. To test
the tool path, ask for a page with `--format image` without attaching a
copy of the page or describing its contents in the prompt.

## Shell guide

There is one MCP tool, `minsh`, with a single string argument.

```json
{"command":"ls /"}
```

### From discovery to a tool call

For example, the agent can inspect `search_graph` before using it. The client
can fetch the tool schema from the service during discovery. Only the second
command invokes the tool.

```mermaid
sequenceDiagram
    participant A as Agent
    participant S as MINSH Server
    participant C as devhost.host
    participant M as Codebase MCP
    A->>S: search_graph --help
    S->>C: Check host grant and route
    Note over C: Check allowlist
    opt Catalog refresh
        C->>M: tools/list
        M-->>C: Tool schemas
    end
    C-->>S: Parameters and examples
    S-->>A: Tool help
    A->>S: search_graph --project demo --query Router
    S->>C: Check host grant and route
    Note over C: Check permissions<br/>and arguments
    C->>M: tools/call
    M-->>C: Search results
    C-->>S: Command result
    S-->>A: MCP response
```

The diagram shortens the tool path for readability. Use the full path
in commands, as shown below.

### Command examples

Each line below is an independent `command` value. Use the actual names
returned by discovery. The examples below assume the TOML configuration
shown above. The interpreter implements a bounded subset of shell syntax.
There is no system shell, implicit working directory or command substitution.

```text
help
cat --help
help filters
cat /AGENTS.md
ls -la /devhost.host/
tree /devhost.host/codebase.mcp --depth 2
cat /devhost.host/codebase.mcp/AGENTS.md
find /devhost.host/projects -name '*.pdf'
grep /devhost.host/projects 'Router'
cat /devhost.host/projects/main.go --lines 1-20
cat /devhost.host/projects/design.pdf
echo '{"pages":[2],"format":"image"}' | cat /devhost.host/projects/design.pdf
cat /devhost.host/codebase.mcp/bin/search_graph
/devhost.host/codebase.mcp/bin/search_graph --help
/devhost.host/codebase.mcp/bin/search_graph --project demo --query Router
/devhost.host/codebase.mcp/bin/search_graph '{"project":"demo","query":"Router"}'
echo '{"project":"demo","query":"Router"}' | /devhost.host/codebase.mcp/bin/search_graph
/devhost.host/codebase.mcp/bin/search_graph --project demo --query Router --format json | jq '.rows[][0]'
/devhost.host/codebase.mcp/bin/get_code_snippet --help
/devhost.host/codebase.mcp/bin/get_code_snippet --project demo --qualified_name demo.Router
find /devhost.host/projects -name '*.go' | grep router | sort | uniq | head -20
```

The Codebase Memory examples assume an indexed project named `demo`.
The three searches pass the same arguments. Codebase Memory 0.13.0
returns text by default. For this query, `--format json` returns a table
with the qualified name in column zero. Check `cols` before selecting a
column for a different query. Pass a name from your search to
`get_code_snippet` in place of `demo.Router`.

Use one path per `ls`. Before calling an unfamiliar tool, run `TOOL --help`.
Help includes a schema-checked example when one can be generated. Replace
sample values before use. Quote patterns containing special characters,
such as `'^(start|stop)$'`. Check current source files when an index
reports drift. A denied or missing path alone cannot establish the cause.
Use the same parameter names for flags and JSON. For a simple list of
named parameters, MINSH rejects undeclared top-level arguments even if
the provider omits `additionalProperties`. For dictionaries, composed
schemas and explicit additional properties, supply a JSON object and
follow the schema shown by `cat TOOL`.

For large directories, use `ls /devhost.host/projects --limit 100`. If
`next_cursor` is present, repeat the same command with `--cursor TOKEN`.
Restart the listing if its contents or permissions change.
Use `--offset-bytes` to resume text from `next_offset_bytes`. For PDF
text, use `--pages 1,2 --format text` or `--pages 1-2 --format text`.
PDF metadata, text and image results include the total document
`page_count` in structured content, even when requesting a single page.
Request at most eight pages per call. To resume a single long page use
`--offset-chars`. Images are native MCP content blocks. Listings and
searches report incomplete results with `truncated`.

`find` and `grep` accept `--depth`, `--limit` and `--cursor`. Check
`scanned` and `reason` on a partial response. Repeat the same query with
`--cursor TOKEN` when `next_cursor` is present. If `incomplete` is true,
some entries could not be read. A cursor resumes the walk, not a snapshot
of all files. Restart if the source tree changes. Narrow the scope before
using a counting pipeline. Partial and resumed pages cannot feed filters.

Use `grep /devhost.host/projects 'TODO'` to search file contents recursively.
Line numbers and recursion are automatic. Put the path before the pattern.
By default, `grep` matches literal text. Use `-E` for a Go regular expression,
both in a search and after a pipe. Put the expression in single quotes to
preserve backslashes, anchors and alternatives.

```text
grep -E /devhost.host/projects 'func.*Execute'
grep -E /devhost.host/projects 'func \(e \*Engine\) Execute'
find /devhost.host/projects -name '*.go' | grep -E '(router|engine)_test\.go$'
```

Each line matches at most once. Escape parentheses to match them literally.
Expressions are limited to 256 bytes and 512 compiled instructions. Invalid
filters stop the command before any MCP tool runs. Keep the same mode when
using a search cursor.

For each page, `scanned` counts entries visited, including directories.
`text_objects` counts text files and virtual descriptions checked for matches.
When the walk passes PDFs or images, `skipped_media` reports counts by type,
for example `{"pdf":1,"image":2}`. A complete text search says nothing about
the contents of those files. Use `cat` to inspect them separately. A resumed
page can revisit the last file of the previous page.

In `find /devhost.host/projects -name '*.go' | grep 'config'`, the filter
matches text in the paths returned by `find`. It never opens those files.
Pipes run on the client host. They can reduce the data sent to the model
even when the upstream service returns a full list. For compatible output
schemas, `TOOL --help` shows how to select a field and preview a few lines.
Adjust the count to your task or omit `head` for all matching lines.

`find` and `grep` visit each directory in name order, depth first.
`grep` searches permitted UTF-8 files. It groups up to 32
files per directory batch and runs up to three concurrent reads, preserving
traversal order. The limits are 16 MiB per file,
64 MiB per search page and 10,000 entries per walk page. Mount exclusions
apply independently of Git ignore files.

Input supplied via `echo` is one JSON object. The first
operation determines the host. Output filters run on that host. Supported
filters are `grep`, `grep -E`, `sort`, `uniq`, `wc -l`, `head`, `tail` and a
limited `jq` for field paths, array iteration and zero-based array indexes.
For example, `.results[].name` selects a field from every result and
`.rows[][0]` selects the first column of every row. An out-of-range index
produces `null`. Negative indexes and slices are unsupported.
Reading instructions and schemas never invokes the corresponding tool.

## Background jobs

```text
nohup grep /devhost.host/projects 'Router'
ls /devhost.host/proc
cat /devhost.host/proc/12345/status
cat /devhost.host/proc/12345/progress
cat /devhost.host/proc/12345/result
cat /devhost.host/proc/12345/stderr
kill /devhost.host/proc/12345
```

Substitute the returned virtual PID. A job belongs to its initiating
API key or local profile. The host continues background work if a chat
or the tunnel disconnects. A client restart marks unfinished jobs as
interrupted. If a provider disconnects during a tool call, MINSH reports
an unknown outcome and marks the job as interrupted. A tool that returns
an explicit error marks the job as failed. Cancellation requests may
leave the external effect unknown.
Never repeat an operation with side effects solely because a connection
was lost.

The client currently admits four background jobs at a time, retains up
to 1,000 records for 24 hours after completion and reserves a 128 MiB
job budget. Expired results become inaccessible immediately. If removal
fails, the client retries cleanup and counts the file against the budget
until removal succeeds. The maximum serialized result is 8 MiB.
The server may reuse a cached
metadata response only after the same connected client confirms the
current digest. File contents, tool results and job data are never cached
by the server.

## Inspect an Open WebUI conversation

The standalone inspector uses only the Python 3.10+ standard library.
From the source tree, run `python3 deploy/inspect-openwebui.py chat.json`
on a local export. Add `--all-branches` to include alternate replies.
The report matches `MCP_minsh` calls to results by ID within each turn.
It shows operation types, reported durations, known error categories and
context events. It omits paths, arguments, message text and raw results.
It never sends or replays commands. Keep the original export private.

Add `--trace` to count image blocks per response and follow a background
job from submission to status and result. The inspector assigns local
numbers to returned job paths. An unmatched job has no observed submission
on that branch. A completed status read can report a failed job. Image
blocks show what the export contains, regardless of what the model saw.
Other chat tools stay outside the MINSH totals. Combine `--trace` with
`--usage` to review both interaction order and token counts.

The report reflects Open WebUI's recorded statuses. A completed call
can still return unexpected fields. Check the original response when
evaluating the model's answer.

Use `--usage` to report recorded input, cached input and output tokens for
each assistant turn, including other tools and the conversation history.
The breakdown by MINSH operation counts text characters in matched responses.
It excludes image data and does not estimate model tokens from text length.
Missing or inconsistent cache counters are reported as unknown.

## Upgrade from earlier MINSH builds

Back up the database while the server is stopped. Preserve the existing
client binary, state and TOML separately. Use the new shell-capable client
and server together. Convert old `[[services]]` entries to explicit MCP
mounts and confirm host selections for existing keys. Previous keys start
with no grants. Finish old server jobs before switching. Test using a
separate installation first. Keep the previous pair for rollback and
follow the [restore procedure](#restore-an-offline-backup) if the current
database cannot be used. Never run `init --wipe`
during an upgrade.

## Verification

The build takes its inputs from [the public source manifest](deploy/source-files.txt).
The [GitHub workflow](.github/workflows/check.yml) checks that the tracked
files in the public repository match this list on pushes and pull requests.
It builds both client targets and the server wheel, compares a second build
from the source archive, and runs native tests on Linux amd64. It has no
signing, publishing or deployment step. Docker, systemd, rollback and
Codebase checks require the separate environments described below.
Review additions to the manifest when introducing files. The archive excludes
Git history, local indexes and unlisted files. Both the server wheel and the
client binaries are built from the unpacked snapshot. Use an empty output
directory and a trusted working copy. A checksum verifies file integrity
against a manifest you already trust.

Build local Linux packages with
`MINSH_PLATFORMS=linux/amd64 MINSH_DIST_DIR="$PWD/dist/pilot" ./deploy/build.sh`.
The output includes `install-client.sh` alongside the platform binaries.
Use a fresh output directory and verify the checksums in that directory
with `sha256sum -c SHA256SUMS`. To test the assembled client, set
`MINSH_TEST_BINARY` to its absolute path for the loopback test.

`release.json` records the source archive SHA-256 and target platforms.
Compare this digest with `minsh --version` and `minsh-server --version`.
For trusted local builds, run
`uv run --no-project --python 3.14 python -IB deploy/verify.py dist/pilot`.
This executes the supplied build in a temporary directory, compares rebuilt
packages byte for byte, installs the wheel and runs the native tests.
Use the same toolchain, including a C compiler for Go race tests. Add
`--check-only` for checksum and metadata checks without executing the
package. These checks do not establish publisher identity.

The Python build and verification scripts pass an explicit set of local
toolchain, cache, locale and certificate settings to child processes.
They preserve `UV_OFFLINE=1` and `GOPROXY=off`. For private registries or
proxies, populate the caches first and run offline. Only the optional
`--systemd` check forwards the user session paths to pytest.
Use a trusted build machine. The initial shell and uv launcher still
inherit your environment, and child processes still run as your OS user.
Running pytest directly also inherits your shell environment.

### Review third-party components

On the build host, keep the same Go toolchain and module cache. Run the
following from the trusted source tree. Omit `--server` for client review
only. Write both files outside the verified package directory.

```sh
python3.14 -B -m deploy.inventory dist/pilot \
  --server dist/minsh-server.tar.gz \
  --client-notices dist/go-notices-draft.txt > dist/inventory.json
```

The report lists modules from each client binary, checks cached module ZIPs
against the build metadata and archived `go.sum`, and matches the embedded
PDFium bytes. The draft includes Go and module root notices. Review PDFium,
its bundled libraries and any additional notices separately.
Keep `client/cmd/minsh-client/licenses.txt` in sync with the toolchain,
modules and embedded PDFium build. The PDFium section lists the source
of each notice collection and the hashes of the module and reference
archive. Check the patched build when updating the reference notices.

For the current server bundle the report checks uncompressed Docker layer
digests and inventories Python distribution metadata and notice hashes in
the application layer without loading the image. Review the base image and
vendored code separately. Inventory results do not establish license compliance.

On Linux amd64, add `--previous dist/previous` to the full verification
command to test two **trusted** release directories. Both builds run
locally on loopback with temporary data and the target build's Python
dependencies. The test enrolls a client once, upgrades both components,
revokes one of two working API keys and reverts both executables on the
same database. It checks that the original owner can sign in, the client
can reconnect, the remaining key can read a test file and the revoked key
still returns HTTP 401. The offline backup stays untouched. This exercises
the native packages. Verify the container and service manager separately.

On Linux amd64, pass `--codebase /path/to/codebase-memory-mcp` to run
the Codebase examples above through the packaged stdio client. The test
requires a trusted static Codebase Memory binary (tested with 0.13.0),
`bwrap` and unprivileged user namespaces. It builds a temporary index
of a sample Go project with no network or access to your existing indexes.

Add `--systemd` to full verification on a Linux amd64 machine with a
running systemd user manager, delegated cgroups v2, unprivileged user
namespaces and util-linux `unshare`. Run as a regular user. The check
creates a transient scope and a private user manager with a temporary
home, runtime socket and unit directory. It exercises installation,
start, restart, stop, automatic startup in a fresh session, revocation,
re-enrollment and removal. It can run together with `--previous`.

After verification, generate a one-command installer on the trusted build
machine. Replace the example directory with your fixed HTTPS release URL.
Repeat with `--stage` for the update command.

```sh
uv run --no-project --python 3.14 python -IB deploy/verify.py dist/pilot \
  --client-url https://downloads.example.org/minsh/releases/v0.1.0
```

Host the unchanged installer, `SHA256SUMS` and platform binaries together.
Distribute the printed command through a trusted channel independent of
the download host. Anyone able to replace that command can replace its
pins. Never generate it from an unverified download.

To package the Linux server after verification, use a local Docker daemon
and Buildx. The builder reads the wheel and a small set of files from
the verified release, pins the runtime and uv base images by digest and
installs locked dependencies. It retains a source-specific local image
and refuses to overwrite an existing tag or output archive.

```sh
uv run --no-project --python 3.14 python -B -m deploy.package_server dist/pilot dist/minsh-server.tar.gz
```

Deliver the printed archive checksum through an independent trusted
channel. The server archive contains `server.json` with the image ID
and source and wheel hashes. It is separate from the reproducible
client and Python packages. To test the unpacked bundle with its matching
image already loaded, set `MINSH_TEST_BUNDLE` to its absolute directory,
`MINSH_TEST_RELEASE` to the verified release directory and `MINSH_TEST_BINARY`
to the native client. Run `uv run --locked python -m pytest -s tests/test_deployment.py tests/test_restore.py`.
This creates isolated Compose projects and temporary volumes on the local daemon.
If automatic Docker address pools are exhausted, set `MINSH_TEST_SUBNET`
to a private IPv4 /28 after checking for conflicts with existing Docker
networks, host routes and VPNs. Run the tests sequentially.

To test a Compose upgrade and rollback on Linux amd64, use two verified
release directories and their matching unpacked server bundles. Load both
images first. Keep the unpacked bundles unchanged. For example, run

```sh
MINSH_TEST_PREVIOUS_RELEASE="$PWD/dist/previous" \
MINSH_TEST_PREVIOUS_BUNDLE="$PWD/dist/previous-server" \
MINSH_TEST_RELEASE="$PWD/dist/target" \
MINSH_TEST_BUNDLE="$PWD/dist/target-server" \
uv run --locked python -m pytest -s tests/test_rollback.py
```

The test replaces the server twice on one temporary volume and checks that
a key revoked after the upgrade stays revoked after rollback. It also checks
cleanup after an interrupted replacement in a separate project. Omit both
bundle variables to test only the wheels and clients without Docker.

Run `uv run --locked python -m pytest -q` and `(cd client && go test ./... && go vet ./...)`.
With Go installed the Python suite also builds the client and tests a complete
loopback session against an isolated server, including approval, file access
and key revocation. No public endpoint or existing installation is required.

## Signed distributions

Use the verifier from a **trusted checkout** on a workstation with Python
3.14 and OpenSSH `ssh-keygen` supporting [file signatures](https://man.openbsd.org/ssh-keygen).
There is no public MINSH signing key yet. Obtain the expected version,
full commit ID and maintainer public key independently of the download.
Keep an OpenSSH allowed signers file outside the download directory,
with one line per trusted key in the form `minsh ssh-ed25519 BASE64_PUBLIC_KEY`.
Use a key dedicated to releases.

### Verify a download

Place the published files, including `RELEASE.sha256` and
`RELEASE.sha256.sig`, in a fresh private directory. Set `COMMIT` and
`VERSION` to the expected values (for example, version `0.1.0`).
From the trusted checkout, run

```sh
python3.14 -B -m deploy.distribution verify dist/download \
  --signers "$HOME/.config/minsh-release/allowed_signers" \
  --version "$VERSION" --commit "$COMMIT"
```

Stop on any error. The verifier checks the signature, exact file set,
digests, version and revision before installation. It never runs the
downloaded installer or loads a Docker image. Keep the verified files
unchanged. You can now transfer `minsh-server.tar.gz` and its verified
digest to the server. Append `--client-url https://downloads.example.org/minsh/releases/v0.1.0`
with your own fixed URL to print a pinned client setup command. Add
`--stage` to download a client for an upgrade. Distribute that command
through a trusted channel. Client machines still need only the tools
listed under [New host](#new-host).

### Prepare and sign

Run the build and verification steps above first. From the repository
containing the release commit, assemble the verified outputs in a new
directory. The example uses the current commit. Check that it is the
intended release revision.

```sh
COMMIT=$(git rev-parse --verify HEAD)
python3.14 -B -m deploy.distribution prepare dist/pilot \
  dist/minsh-server.tar.gz dist/upload --commit "$COMMIT"
```

Preparation requires the entire release commit to match the source archive,
including file paths, contents and executable bits. Extra tracked files,
symlinks and submodules fail the check. To run just this check after
building the packages, before building the Docker image, use

```sh
python3.14 -B -m deploy.distribution check-source dist/pilot --commit "$COMMIT"
```

This compares a single revision. Review the history separately before
publishing a repository. Preparation also matches the saved image metadata
to the source and wheel and compares the server scripts and configuration
with the packaged templates.
It preserves the original client manifest and installer. Review the
resulting `RELEASE.sha256` on the signing machine. Keep the private key
outside the build and distribution directories. Use the exact signature
namespace printed by preparation, for example

```sh
ssh-keygen -Y sign -f "$RELEASE_KEY" -n minsh-release-0.1.0 dist/upload/RELEASE.sha256
```

Verify `dist/upload` as described above before distributing its contents.
For local rehearsals use `--snapshot` instead of `--commit "$COMMIT"` in
both commands, a disposable key and the printed `minsh-snapshot-VERSION`
namespace. A snapshot signature cannot validate a release.

## Optional agent comparison

Run `uv run --locked python -m tests.agent_compare --binary /absolute/path/to/minsh`
to verify that separate function definitions and the virtual shell produce
the same results on a synthetic, read-only project. The comparison uses a
temporary profile. It does not read your client configuration.

For inference, append `--port PORT --model MODEL --pairs 5` with a local
Chat Completions server that supports tool calls and reports token usage.
The runner connects only to the loopback interface. Each line of output is
a JSON record. Compare verified answers, exact JSON formatting, token counts,
model requests and duration separately. Cached input is a subset of input.
An answer in a Markdown code fence can pass the content check while missing
the exact format. The runner does not simulate chat UI middleware.
Use `--pipe-study` for the six instruction variants on the module task.
In a separate run, use `--typed-modules` to measure the client's own help
with a declared output schema and no extra instructions.
