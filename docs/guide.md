# MINSH user guide

[Quick start](quick-start.md) · [Playground](#playground) · [Client configuration](#client-configuration) · [Shell guide](#shell-guide) · [Recovery](#first-sign-in-and-recovery)

This guide covers **MINSH 0.4.1**. Upgrade the server first.
Clients on 0.4.0 can reconnect while you update each host in **Hosts**.
Until a host has 0.4.1, search one explicit path per `grep` call.
[Upgrading an existing installation](#upgrade-from-earlier-minsh-builds)
requires preserving the server database and the client profile.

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

### Docker Compose from GHCR (Linux x86-64)

Follow the [quick start](../README.md#start-a-server) for a release with a
public container image. The repository's `compose.yaml` runs both services
from the same image. Set `MINSH_IMAGE=ghcr.io/anfedoro/minsh-server:latest`
or substitute a published version for `latest`. For an immutable pin use
`ghcr.io/anfedoro/minsh-server@sha256:…` with the registry manifest digest.
Use a unique, stable `COMPOSE_PROJECT_NAME` in `.env` to keep the state volume.
The host port binds to `127.0.0.1` by default. If a separate reverse proxy
needs access, set `MINSH_BIND_ADDRESS` to the server's private address and
restrict the port to that proxy.

If Compose reports that all predefined address pools are fully subnetted,
ask your Docker administrator for a free subnet that does not overlap your
routes or Docker networks. Set it for this project's default network in
`compose.override.yaml` under `networks.default.ipam.config` as a list entry
with a `subnet` field. Leave other projects' networks in place.

Follow [backup and upgrade](#backup-and-upgrade) for an existing installation.
When changing installation methods keep the previous project name, volume
and public origin. Stop the old instance before starting its replacement.

### Offline Docker Compose package (Linux x86-64)

Download the [Linux server archive](https://github.com/anfedoro/minsh/releases/download/v0.4.1/minsh-server.tar.gz). The target
needs Docker with Compose and `sha256sum`. It needs no registry access,
Python, Git or source checkout. Verify the archive against the SHA-256
received through an independent trusted channel **before extracting it**.
If you have the maintainer's signing key on a trusted workstation,
[verify the signed distribution](maintainers.md#signed-distributions) there first.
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
terminal in your browser to register the owner.

### Backup and upgrade

Before changing the image, stop the server and create a private SQLite
backup with an unused filename.

```sh
docker compose stop server
docker compose run --rm --pull never --entrypoint python admin /opt/minsh/check-upgrade.py --backup /var/lib/minsh/before-upgrade.db
docker compose cp server:/var/lib/minsh/before-upgrade.db ./before-upgrade.db
```

Keep the exported backup in protected storage outside this volume.
For GHCR, update the image pin and run `docker compose pull server`.
For offline installations, load the verified new package in a fresh
directory and copy the existing `.env`. In either case run
`docker compose up -d --pull never server`. Skip `init` on updates. Retain the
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
loopback unless you override `MINSH_BIND_ADDRESS`. For existing source
installations, set `MINSH_IMAGE=minsh-server:local` in `.env` before using
the updated Compose file to keep running local builds.

```sh
export MINSH_PUBLIC_BASE_URL=https://minsh.example.org
export MINSH_IMAGE=minsh-server:local
docker build --target development --tag "$MINSH_IMAGE" .
docker compose run --rm --pull never admin init
docker compose up -d --pull never server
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
See [.env.example](../.env.example) for settings. Check `GET /health` for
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

Use the [public installer](../README.md#install-the-client) from an interactive
terminal. The Windows client uses `%LOCALAPPDATA%\minsh` for its profile and
state and installs into the `bin` subdirectory. Linux and macOS use
`~/.local/bin`. Choose an absolute `MINSH_BIN_DIR` to change the destination.
The installer leaves an existing executable, profile or enrollment in place.

With MINSH 0.3.2 on Windows, choosing your entire user profile can stop
setup with `mount overlaps private client files`. If no config was saved,
run `& "$env:LOCALAPPDATA\minsh\bin\minsh.exe" init` in PowerShell.
Choose a dedicated folder such as `C:\Shared` outside the client directory,
or leave the folder empty to connect without sharing files. After saving,
use the same executable with `login` and then `run`.

Starting with 0.3.3, selecting your Windows home directory in `init`
excludes all of `AppData` and top-level `NTUSER.*` files. Existing profiles
are unchanged. On a domain controller, leave the folder empty.

To download only, pass `--stage` to the [verified installer](maintainers.md#standalone-clients).
By default the new binary goes in a `next` directory under the normal binary
directory. Review the [update steps](#update-or-remove-a-packaged-client)
before switching. On Windows, stop the foreground process before replacing
the executable and keep the original for rollback.

### Offline installation

The 0.4.1 server distribution includes a separate offline installer
for Linux x86-64 and Apple silicon. Use `install-client.sh`, the matching
binary and `SHA256SUMS` from that verified distribution together.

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
host to a chat key under **API & Permissions**.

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

**From the owner console**

Under **Hosts**, choose **Check for updates** beside an online client.
The client checks the public client release on GitHub. If a newer stable
build is available, choose **Update to VERSION** and confirm the host and
version. No intermediate releases are required if the new build accepts
your profile. The client refuses to interrupt active calls or background
jobs. During installation, new calls report that the host is busy.

The host verifies the signed checksums, checks the downloaded binary and
validates your existing profile. It keeps the old binary alongside the new
one as `minsh.previous-VERSION` (with `.exe` on Windows). The console
confirms the update when the host reconnects with the requested version.
If it does not reconnect, check `minsh --version` and `minsh service status`
on that host before retrying. To roll back, stop the client and restore
the versioned backup under its original name.

On macOS, client 0.3.0 can report `stopped (loaded)` even when the host
is online. If **Hosts** shows an online 0.3.0 client, use **Check for updates**
there. After **Updated and reconnected**, run `minsh service status` on
the Mac to check the running version, PID and tunnel.

When a newer release is available, **Manual update** appears next to
**Update to VERSION**. Open it for instructions for that host. If the
installation fails, the instructions stay in the same row until you check
again. On Linux and macOS, the client account must own both the executable
and its containing directory. Neither may be writable by group or others.
The installer warns about an existing shared directory without changing
its permissions. Clients from 0.3.6 report ownership and write permissions
separately. Older clients may only report a general installation error.

For clients without remote update support, development builds and detached
Windows processes, follow **Manual installation** below.
If verification fails, check the
[signed client release](maintainers.md#signed-distributions) independently
before proceeding. Set `MINSH_DISABLE_REMOTE_UPDATE=1` in the client process
environment and restart it to disable remote checks and updates.

**Manual installation**

Wait for background jobs to finish. Stop the foreground process or run
`minsh service stop` if you installed a service. Keep the same OS account,
profile and binary directory. Back up your private profile before switching.

**Linux and macOS**

```sh
script=$(curl -fsSL https://raw.githubusercontent.com/anfedoro/minsh/main/install) &&
  sh -c "$script" install --update
```

**Windows PowerShell**

```powershell
& ([scriptblock]::Create((Invoke-RestMethod https://raw.githubusercontent.com/anfedoro/minsh/main/install))) --update
```

The installer selects the pinned public release, verifies its SHA-256,
and runs the new client's `config validate` against your default profile.
It keeps the previous executable beside the new one as `minsh.previous`
(`minsh.previous.exe` on Windows). It skips an identical binary and refuses
downgrades, development builds, links and existing backup files. Archive
an old backup before updating again. If you chose a custom install
directory, set `MINSH_BIN_DIR` to that same absolute path.

For a custom profile, use `--stage` instead. For offline packages use
`sh ./install-client.sh --stage` on Linux or macOS. Check the staged
binary with `--config FILE --state-dir DIR config validate`, back up
the original executable and replace it with the validated copy.

Check `minsh --version`. On Linux, repeat `minsh service install` with
the same profile to refresh an existing unit. Resume with `minsh run`
or `minsh service start` and check **Hosts**. The installer leaves
configuration and enrollment in place. Skip `init` and `login`.
For a compatible rollback, stop the client and restore the backup under
the original executable name, then start the client again.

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
filesystem mounts are read-only. Use separate read-only service credentials
where possible.

### Discover tools in the console

Upgrade both the server and the host client first. Configure the provider
once on the host. Before editing, back up your private config outside
shared folders and wait for active jobs to finish. For an existing mount,
replace the entire `allow_tools` list, including the closing `]`, with
`discovery = "auto"`. Keep its command and environment settings.

```toml
[[mounts]]
name = "codebase"
type = "mcp"
command = ["/opt/mcp/codebase-memory-mcp"]
discovery = "auto"
```

1. Set the absolute path to the executable you trust. Run `minsh config validate` and
   `minsh doctor --providers`. Look for **discovered tool(s)**.
   **Allowed tool(s)** indicates a manual list.
   Changing the live config interrupts active jobs.
2. In **Hosts**, find the service under its host. The connected client
   starts the configured process and requests its tool list without calling
   any tool.
   It sends names and up to 160 characters of each provider description to
   the console. Look for **Auto discovery** beside the count after refresh.
   A plain count with **Local Allow · Not checked** describes configured
   permissions without a verified live listing. Discovery does not scan
   the host or download software.
3. In **API & Permissions**, open the key and find the service on this host.
   Expand it to review the tools. If you trust the provider to describe their
   effects accurately, select **Trust this MCP**. Check the counts and choose
   **Save access**. This affects only this key, host and service.
   To grant just one tool without trusting the provider’s classifications,
   select **Custom access**, choose the individual tool and save.

With **Default service settings**, the client evaluates the trusted service's
MCP annotations each time the catalog changes.

| What the service declares | Default |
|---|---|
| `readOnlyHint=true`, `openWorldHint=false`, no conflicting destructive hint | Allow |
| `readOnlyHint=false`, `destructiveHint=false`, `openWorldHint=false` | Ask |
| Destructive, open-world, missing required hints or conflicting information | Deny |

![A trusted invoice service with one Allow, one Ask and two Deny defaults](service-defaults.png)

In this example, the key can look up an invoice. Adding a note needs a
confirmation. Deletion stays blocked. Export also stays blocked because
the provider supplied no safety hints for that tool.

These are provider claims. Read-only tools can disclose private information.
**Ask** also needs a [trusted chat app](#confirm-an-ask-call-in-the-chat)
and consent for each call. Without confirmation the call stops.

The client sends a fingerprint of the executable, command and advertised
implementation. A mismatch suspends automatic permissions until reviewed.
It cannot detect every change behind a wrapper or remote API. Removing trust
disables inherited permissions. Review separately granted tools as well.
The host can cap all keys with `tool_modes`, for example
`{ delete_project = "deny", index_repository = "ask" }`.
Local stdio has no key and cannot use auto-discovered mounts.
Previous manual grants do not transfer to discovery mode.

The client refreshes on tool list changes and polls about once a minute,
including after failures. An unavailable tool cannot run. A saved grant
applies again if the same path returns in the same mode. Review grants when
replacing a provider or reusing its mount name.

### Check a discovered tool

Use a test host, a separate key and a harmless action with non-sensitive
output. Project names and paths can reach your model. Use an empty test
profile if these are private. For the Codebase Memory mount above, replace
`laptop.host` with the test host name in this prompt.

> Use MINSH to call `/laptop.host/codebase.mcp/bin/list_projects` exactly once. Do not retry or use other tools. Report whether the call returned a result, was blocked or failed. Omit project names and paths.

Open **Access map** for that key. Keep a test folder readable throughout.
In **API & Permissions**, save each change, then retry in a fresh chat.
Check the call in **Events**. A listing or a help request alone does not
show that the tool ran.

| Key setting | Expected result for a newly discovered tool |
|---|---|
| Default service settings, service trust off | The discovered tool stays unavailable. Use a test host because other local resources may be visible. |
| Default service settings, trusted MCP | A closed-world read-only tool runs. Clear trust and verify it becomes unavailable again. |
| Custom access, Deny | The tool cannot run. |
| Custom access, Allow | The tool returns its result, which may be an empty list. |
| Ask, with app trust off | The call stops without executing. |
| Ask, [trusted app with form support](#confirm-an-ask-call-in-the-chat) | Decline once, then approve a fresh request. Only the approved call runs. |
| Deny again | The next call is blocked. Check that the test file still reads. |

These results assume the local policy permits the tool. A stricter local
rule still applies. Revoke the test key when finished.

### Manage an explicit list on the host

Without `discovery`, an empty `allow_tools` grants no calls. New tools
stay unavailable until explicitly listed.

For per-tool limits, add `tool_modes` to the same MCP mount. Use exact
provider names from `allow_tools`. A listed tool without a `tool_modes`
entry keeps **Allow**. A mode cannot add a tool to the list.

```toml
allow_tools = ["list_mail", "send_mail", "delete_mail"]
tool_modes = { list_mail = "allow", send_mail = "ask", delete_mail = "deny" }
```

**Allow** permits a call after argument validation. **Ask** keeps the tool
and its help visible and requires one explicit confirmation per invocation.
**Deny** hides the tool from the agent.
The host applies these limits to local stdio, remote calls, pipelines and
`nohup`. A blocked call creates no background job.

Run `minsh config validate` and `minsh config show`. Use the local CLI to
change a mount, a relative file or directory, or one tool in the allowlist.

```sh
minsh chmod -r workspace/private
minsh chmod +r workspace/private
minsh chmod -x mail.mcp/bin/send_mail
```

The CLI rewrites the private TOML atomically. Formatting and comments
are lost. Keep a backup. Filesystem modes use `l` (list), `r` (read text),
`s` (search text, also requires read), `i` (image), and `p` (PDF).
Create, write and delete bits (`cwd`) are reserved and inert. Only an
explicit MCP tool can receive `x`. No host directory, including the OS
temporary directory, is implicitly shared. The most specific relative
path in a filesystem mount's `rules` table sets the allowed subset,
for example `rules = { "reports" = "lr", "reports/private" = "" }`.
Mount permissions and exclusions always apply. API key rules narrow
this view further and select tools individually. A restricted key needs
a compatible client. A changed grant starts a fresh job and cursor scope.
A downstream call already accepted may still complete.

The remote client stops accepting commands on policy change, reloads the
configuration and reconnects. A reload interrupts active jobs. Restart
stdio sessions manually. Endpoint changes require verifying enrollment.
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

With MINSH 0.3.2 on macOS, if `minsh service status` shows `stopped (not loaded)`
after a restart, run `minsh service start` and check the status again.
Look for both `Service: running` and `Tunnel: connected`.

Starting with 0.3.3, `minsh service restart` on macOS waits up to 20 seconds
for the old job to unload and a new process to run. Check the tunnel separately.

### Windows service accounts

For interactive use, run `minsh run` under a standard user account. Starting
with 0.3.3, new Windows service installations require an explicit account.
The installer does not create accounts, assign privileges or change ACLs.
Upgrading the executable leaves existing service accounts unchanged.
Review **Log On As** in Windows Services before reusing a service.

1. Use an administrator-controlled executable directory and a dedicated
   service profile outside user home directories. Pass the same absolute
   `--config FILE --state-dir DIR` options before `init`, `login` and
   `service install`. Keep the executable and configuration separate
   from writable state. Enroll this profile separately.
2. Register the service as an administrator. On a workstation or member
   server, use `service install --account 'NT SERVICE\minsh'` for a virtual
   account. For a managed service account, use
   `service install --account 'DOMAIN\name$'` with an account already
   provisioned for this host. MINSH checks the name format only. Windows
   controls logon. Domain controllers require the managed account form.
3. Before starting or rebooting, verify **Log on as a service** and grant
   the service read/execute access to the binary, read access to the config
   and modify access to its state directory. Review each existing private
   file, including enrollment files with protected ACLs. The client accepts
   only the service identity, SYSTEM and built-in Administrators as owners
   or allowed principals for private files when running as the service.
   Remove individual setup-user grants. Keep the executable and config
   protected from modification by the service.
4. Start the service and check **Hosts** for the enrolled host. Registration
   alone does not confirm that the service can read its profile or connect.

For Active Directory, prefer a dedicated management host with narrowly
delegated permissions. Expose specific operations through a reviewed MCP
service. Avoid general PowerShell command execution and administrator
profile shares. See [Microsoft's JEA security considerations](https://learn.microsoft.com/en-us/powershell/scripting/security/remoting/jea/security-considerations).

### Troubleshoot client TOML

Run `minsh config validate` before restarting. Starting with 0.3.3, syntax
errors identify the line and column without printing the input. If the
parser points to the next line, check the previous line for a missing
comma, quote or closing bracket. In TOML, use single quotes for literal
Windows paths such as `path = 'C:\Shared'`. When switching to
`discovery = "auto"`, remove the entire `allow_tools` array, including
its final `]`. Run `minsh doctor --providers` after validation.

### Check the running client

`minsh service status` asks the OS service manager for the process ID.
A running service can still be reconnecting. Check **Tunnel** and
**Connected for** separately from **Process uptime**. The running
client reports its own version, executable, configuration path, host,
server origin and last error category. Compare it with `minsh --version`
after an update. A mismatch usually means the process needs a restart.

The client refreshes a private status file in its state directory every
30 seconds while connected. A missing, mismatched or stale snapshot
(older than 75 seconds) yields `unknown`. Use the same `--state-dir`
as the service. `minsh status` also reports the separate detached client.

On Linux, interactive setup and `minsh doctor` check that the systemd user
manager responds, even before you install the service. A warning still
allows you to use `minsh run` in the foreground. `minsh service install`
checks again before creating or replacing the unit. On success it
writes `$XDG_CONFIG_HOME/systemd/user/minsh.service` (by default
`~/.config/systemd/user/minsh.service`) and enables it for future logins.
It resolves relative profile paths at installation time. Use
`minsh service start` for the current session. A background service
that must remain available after logout needs a persistent user manager.
If both `XDG_RUNTIME_DIR` and `DBUS_SESSION_BUS_ADDRESS` are absent,
MINSH checks ownership and permissions on `/run/user/<uid>` and its
bus socket before supplying the runtime directory to `systemctl --user`.
It preserves explicit session settings.

If the manager is unreachable, log in directly as the account that will
run MINSH and check `loginctl user-status "$(id -u)"`. If the runtime
directory or bus is missing, let systemd create it. For a server that
needs to run MINSH from boot and after logout, an administrator can enable
lingering for that account. Run these commands from the MINSH account
so the shell selects its UID before invoking sudo.

```sh
sudo loginctl enable-linger "$(id -u)"
sudo systemctl start "user@$(id -u).service"
```

Run `minsh doctor` again, then `minsh service install` and
`minsh service start` as the regular user. MINSH never enables lingering
itself. On systems without systemd, use `minsh run`.

On temporary network loss, the client retries. If the gateway rejects
the tunnel credentials, the client exits with status 77 and the managed
Linux unit stops retrying. Check `minsh service status` and the configured
endpoint. To reconnect a revoked host, run `minsh login`, approve the
new code in **Hosts**, then run `minsh service start`. Assign the host
again to the intended keys in **API & Permissions**. Previously issued job paths
and listing cursors stay invalid.

By default, `doctor` checks the executable for each external MCP mount
without starting it. Run `minsh doctor --providers` to start a separate
stdio process for each mount with allowed tools. The check initializes
each provider, lists its tools and verifies the allowed input schemas.
It never calls a tool. Provider startup can have side effects, so use
this option only with trusted commands that support a second instance.

## Playground

Open **Tools → Playground** in
the owner console to try a prompt with the built-in agent. No MINSH API key,
external chat application or new client enrollment is required.

![Playground on two example hosts, with the bank export selected on the access map and in the request log](playground.png)

### Continue or clear a chat

Follow-up messages include earlier questions and final answers from this chat.
Each message gets a fresh tool run. Tool traces, internal reasoning, approvals
and interrupted attempts stay out of subsequent prompts. Earlier answers may
still contain private information from tools.

The browser remembers the last model, saved API address and reasoning level.
The current tab keeps completed turns across page reloads and server restarts.
Test access stays in memory. After a reload, **Test access reset** appears
above the chat. Select the hosts again and re-enter a temporary API key if
needed. The request log and map show the latest run and reset on reload.

Choose **New chat** beside **Chat** to clear the conversation and current
trace while keeping your settings. Applying another API address starts a
new chat. Switching models at the same address keeps the conversation.
Signing out clears the chat in this tab. The server does not store a chat
archive.

### Connect a model

The **MINSH server** connects to an OpenAI-compatible Chat Completions API
with function calling. The address list starts empty. Only the owner can
manage it in **Model controls**. Addresses are stored in the MINSH database.
Changes take effect immediately without restarting the server.

With Docker, loopback points inside the container. Use a reachable service
name on a shared network or a trusted host address. Only configure providers you
trust with the prompt and selected tool results. Use HTTPS across networks.
MINSH sends requests directly and follows no redirects.

1. Choose **Set up model** or click the current model in **Chat**.
2. Enter the **Model API base URL** or select it from **Saved**. Keep
   credentials out of the URL. If needed, enter the provider's temporary
   API key in its own field. **Test connection** requests the model list
   without saving anything. The key goes to MINSH and the selected provider.
   Enter it again after changing the address or starting a run.
3. Choose **Save address** before using a new URL in a run. Only the URL
   is saved. Editing the URL and saving adds another entry. To delete one,
   select it and choose **Remove**. Active runs using a removed address
   stop at the next check. Requests already sent may finish.
4. Choose the model. When llama.cpp lists presets or aliases, the picker
   shows those entries and hides unnamed cache variants. Display names use
   the shortest alias. Requests still use the original model ID. To use a
   hidden variant, choose **Enter a model ID…** and paste its ID.
5. After applying the settings, use the lightbulb next to the model in
   **Chat** to choose a reasoning level for the next run. **Default** omits
   `reasoning_effort`. The control is disabled during a run and when the
   provider advertises no levels. If the llama.cpp catalog omits the levels,
   **Apply to next run** requests `/props` with `autoload=true` for the
   selected model. This can take a moment and may displace another model
   on a shared server. Playground reads `chat_template_caps.reasoning_effort_levels`
   without sending a prompt or calling tools. Browsing the list does not
   load models. If the check fails, apply the model again to retry.

### Review test access and run a prompt

Check the host names above the conversation before sending. With **No hosts
selected**, sending or replaying a prompt offers **Configure access** or
**Continue without hosts**. Continuing applies to this run only. The model
can still use local commands such as `help` and `ls /`. A host path in a
prompt never grants access.

Choose **Test access** to select a host. The permission editor and router
follow the same rules as external clients. **Default service settings** uses
the host's folder and manual service permissions. Auto-discovered services
need explicit trust for their defaults. Use **Custom access** to narrow
folders, paths, operations and tools. Enable **Confirm Ask calls in Playground**
to review Ask requests yourself. The host always enforces its own restrictions.
These choices never modify a saved key. A connection or catalog change may
require reviewing the host before a new run.

**These calls are real.** Review the command before choosing **Allow once**.
**Replay** runs the last prompt with the preceding conversation and current
settings. A successful replay replaces the last reply and can repeat side
effects. During a run, the arrow in the green send button changes to
a square. Press it to stop the agent. A command already sent to a host
may still complete. Sequences, pipelines and background operations use the
same command parser as external calls. A sequence stops at the first error.
Image results require a model API that accepts image content in tool messages.

Drag the top-right grip of the prompt box up to expand it or down to
shrink it. The browser remembers its height. Double-click the grip to reset.

Select a step in the chat or **Request log** to inspect the route, command,
reply, approval and timing. **Local** means MINSH handled the operation.
**Router denied** means MINSH blocked it. **Sent to client** indicates
dispatch. **Client denied**, **Client error** and **Client replied** distinguish
a confirmed refusal, an error and a successful response. A hidden object and
a missing file can give the same error. Playground explains a restriction
only when the selected permissions or host policy establish it. External
clients keep their original error messages.

The map includes addresses mentioned in commands
even when the host was outside **Test access**. **Not selected** marks such
an address and does not confirm the host exists. A crossed dashed line means
MINSH stopped the request before sending it. To grant access for a new run,
open **Model controls → Test access** and select the host and resources.
**Tracing** follows the latest call automatically.
Switch it off to keep your selection. Drag the dividers to resize the chat
and map, or focus a divider and use the arrow keys. Double-click a divider
or press Enter to reset it. This browser remembers the proportions.
Collapse **Request log** to give the map more space. On narrow screens, switch between
**Chat**, **Map** and **Request log**. Reported token counts sum the model
turns, including any repeated input. They do not measure unique text.

**Export JSON** previews the current run. By default the export includes
timings, stages, outcomes and reported usage. The optional full export includes
the host aliases, resources and operations at the start of the run, plus each
operation's stage and reason for failure. Later permission edits do not change
this snapshot. An incomplete inventory cannot describe every permission.
The export omits connection settings, provider identities, approval tokens
and binary payloads. Recognizable credentials in free text are masked. Review
the preview for sensitive information before sharing. Playground does not save conversations in the
event journal or mix them with external key traffic.

## Connect a chat

### Owner console

![Overview with seven days of illustrative traffic, failed calls, connection counts and recent changes](overview.png)

The chart above uses sample data. Select a metric to investigate the
underlying events. A failed call can be a malformed command from a model.
Check the recorded outcome before diagnosing a server or client failure.

Open the server address in your browser and sign in with a passkey.
Choose System, Light or Dark in the header. The menu button switches
between icons and labels on desktop and opens the menu on mobile.

- **Overview** counts completed MINSH calls over seven UTC dates, including
  today's calls, root discovery and server denials. An Ask continuation
  completes the original call. Failed bearer checks count separately.
  The first card plots all calls and the **Failed calls** subset on the same
  daily scale. A call can fail because of an invalid command, a timeout,
  an unavailable host or a server error. Access denials count separately.
  Select **Failed calls** to see the recorded reasons in **Events**.
  Trends start on the first recorded day. **Hosts online** shows current
  connections.
  Choose **Host requests** for daily host totals including those recorded
  before the upgrade. These overlap with MCP calls and are never added to
  them. Hover or focus a day for its breakdown. Select a day in **MCP calls**
  or **Protocol** to inspect matching events. A dash marks a date before
  recording began.
- **Protocol** tracks discovery, initialization, tool listing, pings and
  server-observed protocol errors separately from tool execution. A response
  sent by MINSH does not confirm that the chat app accepted it.
- **Events** lists the latest 5,000 calls, protocol events and connection changes for those
  dates, hourly totals for rejected bearer credentials and up to 50 recent
  access changes. Missing credentials do not count as rejected keys.
  Hourly totals expire after seven UTC dates and daily totals after 30.
  A client error without an explicit decision remains an error. Expand a
  call to see its duration, Ask outcome if available and current permissions.
  Choose **Show on map** to inspect that call in context.
- **Access map** shows the hosts assigned to a selected key. The first node
  shows the current [agent name](#choose-what-a-key-can-use) or **AI Agent**,
  with the key name underneath. Recorded calls use the current name too.
  Select a host to inspect its local catalog and the key's rules. A listed
  resource can still be restricted. **Edit access** opens the key's permission editor.
- **Tracing** starts off. Turn it on to follow the selected key across hosts.
  This opens **Request log** and animates the observed legs of each call
  unless your device requests reduced motion. Timing is illustrative. The
  live log keeps up to 60 entries, including protocol exchanges handled
  on the server. Turn Tracing off to stop the stream and freeze the list.
  Returning to the map after leaving it starts with Tracing off.
- Overview and the live map refresh their snapshots every 30 seconds while
  visible. Use **Refresh** to reload Events or check a snapshot immediately.

### Shell diagnostics

In **Events**, expand **Shell diagnostics** to see recurring problems in the
last seven UTC days. Choose a UTC date to narrow the period. The category
and result filters apply to the event list only. Collection starts with
the 0.4.1 upgrade. Earlier events do not populate the counters.
A gap warning means some calls may be missing.

![Shell diagnostics in Events showing a rejected flag, a client error and a linked correction on a test installation](shell-diagnostics.png)

Each row counts one kind of problem against all calls with the same command,
source, model and reasoning effort. A command in a sequence counts separately.
Playground has its own totals and stays out of external MCP activity.
The counters store fixed labels and counts. They exclude arguments, paths,
prompts, replies, credentials and identities. The console omits unknown model
names and reasoning levels.

Use the stage to decide what to check first.

- **During validation** means the server rejected the command before dispatch.
  For an unsupported flag, consult `help grep` or the corresponding command help.
- **At the router** can indicate a missing grant. Review the selected hosts
  and operations. A connection change with unchanged permissions is an
  interruption in transit. Check the outcome before repeating a call.
- **On the client** means the request reached the host. For example, a host
  running 0.4.1 can report an invalid regular expression. An older client
  may report only that execution failed.

An MCP client can explicitly link a correction to a validation error. Copy
`result._meta["minsh.dev/errorId"]` into `params._meta["minsh.dev/corrects"]`
on the corrected `tools/call`. Use the same key and command type for one
standalone operation. Each reference can be used once within five minutes
while the server holds it in memory. A later success alone does not count
as a correction. Unlinked calls, including Playground calls, and uncertain
outcomes leave the correction unknown. MINSH never retries a command
automatically.

### Inspect a request

In **Events**, expand a call and choose **Show on map**. The map opens a
static view with the selected call highlighted in **Request log**. Scroll
up or down for calls from the same API key to the same host, including
successes around an error. Select a row to update the diagram and details.
**Back to events** restores the filters and reopens the original entry if
it is still on that page. **Tracing** switches to live activity.

The arrows show whether MINSH sent the call to the host and received a
reply. A missing reply leaves the outcome uncertain. Service and tool
names appear when recorded. A background call covers submission only.
Inspecting a record never runs the command again.

To diagnose future calls, select the API key and host on **Access map**
and choose **Logging** below the diagram. This works even with Tracing
off and the browser closed.

| Mode | Details available to the owner |
| --- | --- |
| Standard (default) | Event metadata only |
| Errors only | Command and response for errors. Access denials are a separate outcome. |
| Debug | Command and response for successful, denied and failed calls |

Enhanced logging covers calls associated with the selected grant. Server
commands such as `ls /`, unknown hosts and protocol exchanges have no
such grant. For a sequence, each command has its own entry and result.
**Response JSON** shows the MINSH tool result, excluding the surrounding
transport and chat conversation. Check the truncation notice for large
results. A host may return only a generic error.

**Commands and responses may contain secrets or file contents.** Both
enhanced modes require confirmation and return to Standard after 15
minutes. Calls must start and finish during that recording window.
Standard stops recording and keeps earlier details until they expire.
**Clear details** stops recording and deletes the current grant's details.
Changing access replaces the grant and disconnects it from prior recordings.

Details stay in server memory for up to one hour, with a 64 KiB preview
per field. The server keeps up to 256 entries or 8 MiB across all grants,
evicting the oldest first. Restarting clears details and resets all modes.
The normal event database and live stream contain metadata only. Only
opening a specific call fetches its details. Older metadata cannot be
used to reconstruct commands or responses.

### Inspect a host

Open **Hosts**. Each connected host lists its shared folders and MCP
services below the client version. Folder cards show local permissions.
Expand a service to see its tools. You can keep multiple services open to
compare them. On older consoles, expand **Resources** first.

The [quick start](quick-start.md) uses two clients with one read-only
folder each. This example adds invoice and mail services to archive.host.
Only office.host has a newer client available.

![Two connected clients showing their versions, shared folders and permissions](hosts.png)

Opening the host inventory does not browse files or start providers.
**Last seen** reflects the latest catalog.
Refresh after changing local permissions or discovering a service. Use
public-safe mount names and descriptions. The server stores daily counts
and shows seven-day totals. Service counts include accepted background
requests and exclude discovery and help. **Recent access changes** shows
the last 50 events without raw keys or command arguments.

### Refresh one MCP service

With server and client 0.3.4 or later, open **Hosts**, expand the
affected MCP service and choose **Rediscover**. MINSH lets active calls finish
and pauses new calls to that service across all keys. The client requests
`tools/list` over the existing session, opening one only if necessary. It
checks the catalog and tool schemas without calling a business tool.
Other services and the host tunnel stay connected. During the check,
host-wide listings can omit the paused service. If a call is still running
after ten seconds, the refresh stops. Retry once that call finishes.

Rediscovery keeps saved rules and trust settings. A new tool can inherit
trusted host defaults. A changed provider identity requires review.

After a successful refresh, the service card shows the tools reported
by the service, including tools the host blocks. Hover over the lock, focus
it with the keyboard or tap it to see the reason. The same lock appears in
**API & Permissions → Custom access**.

- **Outside the host list** means the tool is missing from `allow_tools`.
  The updated client reports its name and restriction to the owner console
  without sending the tool description or schema.
- **Denied by the host** means `tool_modes` explicitly sets the tool to `deny`.

Locked tools stay hidden from agents. Only a change to the host profile can
lift the restriction. A key’s own **Deny** remains editable. Clients through
0.3.4 omit tools outside `allow_tools` from the inventory.

To replace custom tool permissions, save pending edits first. In
**API & Permissions**, open the key, locate its host under **Custom access**
and choose **Restore defaults** for the affected service. Confirming starts
rediscovery and saves the defaults for that key, host and service only.
This can allow previously blocked tools or remove explicit grants. For
automatic discovery, an untrusted service defaults to Deny. A trusted
service uses the fresh catalog and local limits. Future tools on a custom
grant still require review. Folder permissions and other services' rules
stay unchanged. As with other permission edits, a change starts a new job
history for the key on this host.

The server saves the decision and any rule changes together. Requests that
waited for the service get a fresh access check before dispatch. A request
can time out while waiting. MINSH never replays an already dispatched call.
If the check fails before saving, the previous rules stay in place.
If the connection drops after saving, **Recovery required** means calls
remain blocked until the client reports the expected catalog revision.
Reconnect or run **Rediscover** to verify it. If the catalog has changed,
review the service and its permissions before restoring defaults.

### Choose what a key can use

In **API & Permissions**, give the key a name and optionally fill in
**Agent name** (up to 80 characters). For example, the access map can show
**Invoice reviewer** above **API key · Finance read-only**. To rename an agent,
expand its key under **Active keys**, edit the field and choose **Save name**.
Clear the field and save to restore **AI Agent**. The key and its permissions
stay the same.

The name is a display label you choose. MINSH identifies calls by key.
Several agents can share a key, but their calls appear together and they
share the same access and logging settings. Give each agent a separate key
to investigate its requests, tune permissions or revoke access independently.

To grant access, check a host and choose its access mode.

- **Default service settings** follows local folder permissions, manually
  listed tools and trusted services, including future additions. Folder
  access is read-only. Creating, editing and deleting files are disabled.
  Saving this mode replaces custom rules for this host. Existing **Full
  access** grants use this mode with no services trusted on upgrade.
- Switching to **Custom access** copies the current defaults into the editor.
  Adjust individual tools or folder operations. For text search,
  select List, Read and Search. Add a path such as `workspace/reports`
  to override its parent. A blank subpath rule blocks that path.
  Reopening a saved custom grant keeps your choices. New tools stay denied
  until you grant them. **Default · Allow** and **Default · Ask** depend
  on the service remaining trusted and the tool keeping its classification.

The stricter permission wins. The editor shows the effective result when
the host restricts a key further. The client checks again before execution.

The quick start key can list, read and search both workspaces. It has
no image or PDF permission. Only put fictional files in these folders.

![Custom access for the Invoice check key on both hosts](api-key.png)

Choose **Save access** to apply edits. A change to a host's permissions
starts a new job history for that key on that host. Uncheck a host to
remove access. A key with no hosts has no host access.

Copy the secret at creation. Configure Streamable HTTP at `/mcp`
using `Authorization: Bearer <key>`. Existing MCP connections to `/` still work.
Opening the root in a browser redirects to `/admin`. An integration requiring OAuth
cannot connect directly. **Revoke key** disables the key everywhere.
Revoking a host closes its tunnel and requires new enrollment. Use
**Delete** on a revoked host to remove its entry from the list.

### Confirm an Ask call in the chat

Use a separate key for each chat app. Under **API & Permissions**, expand the key,
select the host, enable **Trust this app to confirm Ask calls** and save.
The switch starts off, including for keys using service defaults.
Enable it only for a client you trust to show the form to a person.
The app sends the decision and could answer automatically. Local stdio
uses the application that started the client as its trusted interface.

The form identifies the virtual tool path and whether the operation runs
in the background. Review the arguments in the original call before you
select **Allow this call once**. The form omits argument values. Decline
if you cannot verify the intended change. A text reply in chat cannot
approve a call. A missing form, unchecked box, cancellation, timeout or
changed grant blocks execution. A background job gets its ID only after
approval. Approval of a tool with multiple capabilities covers that
specific call, including any external effects.

MINSH supports form elicitation over [MCP 2025-11-25](https://modelcontextprotocol.io/specification/2025-11-25/client/elicitation)
and the [MCP 2026-07-28 retry flow](https://modelcontextprotocol.io/specification/2026-07-28/basic/patterns/mrtr).
The remote dialog lasts at most 55 seconds. Both HTTP requests must reach
the same MINSH process. Update the server and host client before enabling
confirmation. Chat apps without form support can still run Allow tools.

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
cat /devhost.host/projects/design.pdf --pages 2 --format png
echo '{"pages":[2],"format":"image"}' | cat /devhost.host/projects/design.pdf
cat /devhost.host/projects/design.pdf --pages 2 --format png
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

Since 0.4.0, `ls` and `cat` can group absolute paths on one host. Place
flags before the paths and options such as `--lines` after them.

```sh
ls -la /devhost.host/projects /devhost.host/notes
cat /devhost.host/notes/plan.md /devhost.host/notes/status.md
cat /devhost.host/projects/*/README.md 2>/dev/null | grep 'Release'
```

Unquoted `*`, `?` and bracket patterns in `ls` and `cat` match visible entries
one directory level at a time, in name order. Start a pattern with a dot to
match dotfiles. Quote literal wildcards. Host names must be explicit.
Each match still requires permission for the operation. In particular,
a listed file may be unreadable. A missing match or failed operand marks
the response as an error. Check for partial output before drawing conclusions.
Filters apply to the combined successful output without the path headings.
Use `--json` for per-path results. Run a background job or resume a listing
cursor with one concrete path. Older clients need separate commands.

A standalone `2>/dev/null` at the end of a stage is accepted for compatibility.
MINSH opens no destination and still reports errors. Other redirects remain
unsupported. Use `;` for independent commands. Execution stops at the first error.

Before calling an unfamiliar tool, run `TOOL --help`.
Help includes a schema-checked example when one can be generated. Replace
sample values before use. Quote patterns containing special characters,
such as `'^(start|stop)$'`. Check current source files when an index
reports drift. A denied or missing path alone cannot establish the cause.
Use the same parameter names for flags and JSON. For a simple list of
named parameters, MINSH rejects undeclared top-level arguments even if
the provider omits `additionalProperties`. For dictionaries, composed
schemas and explicit additional properties, supply a JSON object and
follow the schema shown by `cat TOOL`.

Commands return compact text by default. Append `--json` to the end of
any command or pipeline to request structured content, for example
`ls / --json`. Plain text becomes a `text` field. Quote a literal final
`'--json'` argument. Filters already receive the original structured
data. Images remain native MCP blocks in either mode.

For large directories, use `ls /devhost.host/projects --limit 100`. If
`next_cursor` is present, repeat the same command with `--cursor TOKEN`.
Restart the listing if its contents or permissions change.
Use `--offset-bytes` to resume text from `next_offset_bytes`. For PDF
text, use `--pages 1,2 --format text` or `--pages 1-2 --format text`.
With `--json`, PDF metadata, text and image results include the total document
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

### Search file contents

Use `grep /devhost.host/projects 'TODO'` to search file contents recursively.
Line numbers and recursion are automatic. This form also works on 0.4.0.
By default, `grep` matches literal text. Use `-E` for a Go regular expression,
both in a search and after a pipe. Put the expression in single quotes to
preserve backslashes, anchors and alternatives.

```text
grep -E /devhost.host/projects 'func.*Execute'
grep -E /devhost.host/projects 'func \(e \*Engine\) Execute'
find /devhost.host/projects -name '*.go' | grep -E '(router|engine)_test\.go$'
```

With 0.4.1 on both ends, put the pattern first to search several absolute
paths or unquoted path globs on one host. Use one `--include` filename
glob to filter files at every depth. A filename glob has no slash and can
contain up to 256 bytes.

```sh
grep -Rin --include='*.md' 'setup' /devhost.host/projects /devhost.host/notes
grep -hin 'setup' /devhost.host/notes/*.md /devhost.host/projects/*/README.md
grep /devhost.host/notes -i 'setup'
grep /devhost.host/notes 'setup' --json 2>/dev/null | head -c 1024
```

`-R` and `-r` both keep the existing recursion and symlink rules. Each path
requires permission. `-h` omits filenames in text output and `-hn` retains
line numbers. Structured matches still identify the source. Use `--json`
before a pipe to filter the serialized search result, or before `;` to format
that search within a sequence. `head -c N` returns up to N bytes of text,
ending at a UTF-8 character boundary. A preview may contain incomplete JSON.

The whole search shares one scan budget and result limit. For a truncated
batch, narrow the search or repeat it with one concrete path. Cursors and
background jobs require a single concrete path. Keep the same filename
filter when resuming. A pipeline rejects incomplete search input.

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

Separate up to 16 independent commands with `;`. Each runs in order with
its own access checks. The first error stops the sequence. Earlier operations
are not rolled back. Run tools that need confirmation separately. A final
`--json` returns the ordered `results` array for text commands. Quoted and
escaped semicolons are literal, including the `\;` in `find -exec`.
Use standalone `echo` for labels. Unquoted `--help` also works after arguments.

```text
cat /devhost.host/AGENTS.md; echo ---; ls /devhost.host/codebase.mcp/bin
ls /devhost.host/projects | grep -i 'mcp'
ls /devhost.host/projects | grep -Ei 'mcp|shell'
cat /devhost.host/projects/README.md --help
```

Input supplied via `echo` to a pipeline is one JSON object. The first
operation determines the host. Output filters run on that host. Supported
filters include `grep`, `sort`, `uniq`, `wc`, `sed`, `head`, `tail` and a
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

## Upgrade from earlier MINSH builds

For an upgrade from 0.4.0, [back up the server](#backup-and-upgrade) and keep
the database and each client profile. Existing pairings and grants carry over.
The server provides [Shell diagnostics](#shell-diagnostics) immediately.
Update clients for the new [search syntax](#search-file-contents), byte
previews and detailed client error categories. During a rolling upgrade the
server can advertise features that older clients cannot run yet.

When upgrading from 0.3.2 through 0.3.7, keep the server database and each client profile.
Update the server first. Existing keys retain their assignments and no MCP
service becomes trusted automatically. In **Hosts**, choose **Check for updates**
and **Update to 0.4.1** for one host at a time. Wait for **Updated and
reconnected** and confirm the client version. On each host, the optional
`minsh doctor --providers` check verifies its local catalog. Review the
[service defaults](#discover-tools-in-the-console) before enabling trust.

Upgrading keeps saved Custom access rules, including Deny. To replace the
settings for a single service, use [Restore defaults](#refresh-one-mcp-service)
after updating that host. Rediscover alone keeps existing rules.

For three-state tool permissions, update the server first. The new client
requires permission protocol version 2. Clients from 0.2.0 can still use
existing grants on the new server. If a key has an **Ask** rule on an
older client, the server blocks that key on the entire host until the
client is updated. Other hosts and keys are unaffected.

For 0.1.x, upgrade the server first, then [update each client](#update-or-remove-a-packaged-client).
Existing active host grants keep their permissions. Review them under **API & Permissions**.
Older clients cannot show their resource tree or serve requests with custom
rules. After both sides are updated, choose **Custom access** to restrict
a grant. For integrations that read MCP structured content, append `--json`
to the command.

Back up the database while the server is stopped. Preserve the existing
client binary, state and TOML separately. Use the new shell-capable client
and server together. Convert old `[[services]]` entries to explicit MCP
mounts and confirm host selections for existing keys. Keys that predate
host assignments start with no grants. Existing host assignments are
preserved. Restore a matching pre-upgrade backup before downgrading.
Older servers cannot enforce resource restrictions. Finish old server jobs before switching. Test using a
separate installation first. Keep the previous pair for rollback and
follow the [restore procedure](#restore-an-offline-backup) if the current
database cannot be used. Never run `init --wipe`
during an upgrade.
