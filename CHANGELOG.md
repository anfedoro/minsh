# Changelog

## 0.4.1

- **Shell diagnostics.** In Events, see which commands fail, how often and
  where they stop. Seven days of counters distinguish external MCP calls
  from Playground calls. Only explicitly linked corrections count. The
  counters exclude arguments, file paths, results and identities.
- **Search.** Use `grep` with several paths or unquoted globs on one host.
  Filter filenames with `--include`, use `-R` without following symlinks
  and hide filenames with `-h`. Each match still requires permission.
- **Previews.** Format a search as JSON before a pipe or within a sequence.
  Use `head -c N` for a byte-limited text preview that preserves UTF-8.
  Incomplete searches cannot feed a pipeline.
- **Routing.** A lost connection with unchanged permissions is recorded as
  an interruption. Invalid paths such as `//` fail validation before dispatch.
  Playground reports the command type even when validation fails early.
- **Upgrade.** Back up the database, upgrade the server, then update each
  host for the new syntax and detailed client diagnostics. Clients on 0.4.0
  can reconnect and continue using their existing commands.

## 0.4.0

- **Playground.** Test a prompt from the owner console with a model of your
  choice. Review Test access, follow calls on the map, inspect failures and
  export a run. The built-in agent needs no MINSH key. It uses the same
  routing and host restrictions as external agents. Tool calls are real.
- **Model controls.** Manage API addresses without restarting the server,
  select a model and adjust reasoning when the provider advertises levels.
  The address list starts empty. Completed turns survive reloads in the
  current tab. Test access resets explicitly and requires a fresh selection.
- **Overview.** Compare calls and failed calls on one chart. A failed
  command may reflect invalid input, a timeout or a host or server error.
- **Virtual shell.** List several paths and read several files on one host,
  including visible matches of unquoted glob patterns. The introductory
  tool description now covers `tree` and other built-ins. A trailing
  `2>/dev/null` is accepted without hiding errors or redirecting output.
- **Upgrade.** Back up the database, update the server, then update clients
  for the new path syntax. Review the [Playground guide](docs/guide.md#playground)
  before sending data to a model provider.

## 0.3.7

- **Events → Show on map** opens the selected call with its recorded route,
  outcome, approval and timing. Browse earlier and later calls for the same
  key and host. Returning to Events restores your filters and page.
- **Access map** starts with Tracing off. Turn it on to follow live requests
  and animate their paths. Tracing is independent of request logging.
- **Request details.** Standard keeps metadata only. For one API key and
  host, enable Errors only or Debug for 15 minutes. Commands and responses
  may contain sensitive data. Details expire from server memory within an
  hour and can be cleared immediately.
- **Agent names.** Optionally name an agent when creating a key or edit its
  name under Active keys without changing permissions. Both live and
  recorded maps use the current name.
- **Upgrade.** Back up the database before starting the server. Existing
  keys get an empty agent name. Clients on 0.3.6 can use these features
  without an update.

## 0.3.6

- **Hosts.** Each host has a separate header with connection status and
  platform. Folders and MCP services are visible immediately. Expand several
  services together to compare tools and host restrictions.
- **Client updates.** Manual instructions appear alongside an available
  update and remain accessible after a failed installation. Current clients
  no longer show an unrelated disclosure above their services.
- **Linux and macOS.** The installer warns about shared write access and
  ownership of an existing installation directory. The client distinguishes
  ownership problems from shared write permissions on the executable or
  directory. Existing permission checks and access rules are unchanged.

## 0.3.5

- **MCP Rediscovery.** Hosts and Custom access now show a lock explaining
  which tools the host blocks. Update the client as well as the server to
  see names outside the host’s `allow_tools` list. Refreshing the catalog
  does not grant access to those tools.
- **API & Permissions.** Each host has a separate card with its name and
  connection status. You can revoke an existing key grant while the host
  blocks the tool. Lock hints stay open after scrolling to the button.
- **Linux user services.** Interactive setup and `minsh doctor` now warn
  when the systemd user manager is unreachable and explain how to restore
  the session or run in the foreground. `minsh service install` checks the
  manager before writing or replacing the unit.

## 0.3.4

- **Rediscover one MCP service** from Hosts using its existing session.
  Active calls can finish. New calls wait for a fresh permissions check
  while other services stay available. Requires an updated server and client.
- **Restore defaults** for a single service under a key's saved Custom access.
  The console asks for confirmation before replacing tool overrides. The
  client verifies the catalog first. If activation cannot be confirmed after
  saving, calls stay blocked until the catalog matches the saved decision.

## 0.3.3

- **MCP service defaults.** In **API & Permissions**, choose which discovered
  services to trust for each key and host. MINSH maps explicit, closed-world
  read-only hints to **Allow** and non-destructive changes to **Ask**.
  Destructive, external and unclassified operations default to **Deny**.
  Existing keys gain no trust on upgrade. Update both server and client.
- **Permission editor.** **Default service settings** replaces **Full access**.
  Switching to **Custom access** starts with the current folder permissions
  and trusted service defaults. Expand a service to review individual tools.
  Confirmation still requires a separately trusted chat app.
- **macOS restart.** `minsh service restart` waits for the old LaunchAgent
  to unload and a replacement process to start. A failed status query or
  timeout now reports an error. Check tunnel connectivity separately.
- **Windows setup.** Sharing your own profile during `init` now excludes
  `AppData` and `NTUSER.*`. This fixes setup with the default client state
  directory while keeping the private directory check in place. Existing
  profiles are unchanged.
- **Windows service installation change.** New registrations require an
  explicit `--account`. MINSH no longer defaults to LocalSystem. Domain
  controllers show a warning and reject virtual service accounts.
  Review [service permissions](docs/guide.md#windows-service-accounts)
  before starting. Upgrading an existing service keeps its identity.
- **Configuration diagnostics.** Client TOML syntax errors include the line,
  column and a short hint. Type errors include the line when available.
  Diagnostics omit the original text, keys and values.

## 0.3.2

- **Automatic MCP tool discovery.** Set `discovery = "auto"` on a configured
  MCP mount to review its tools in **Hosts** and set per-key **Allow**, **Ask**
  or **Deny** in **API & Permissions**. Search larger catalogs by name or
  description. Check discovery locally with `minsh doctor --providers`.
- **Access defaults.** Newly discovered tools require explicit custom grants.
  Full access and existing manual grants do not enable them. Local limits
  still apply. Upgrade both components to use discovery. Existing manual
  configurations need no changes.

## Client 0.3.1

- **Fixed on macOS.** A running client could appear as `stopped (loaded)`
  with an offline tunnel and unknown version. MINSH now reads the LaunchAgent's
  own state and PID, ignoring nested entries in `launchctl print`.
- **Added regression coverage** for nested state and PID fields with running,
  stopped and missing job states.
- **Upgrade** from 0.3.0 in **Hosts** with **Check for updates** and
  **Update to 0.3.1**. Server 0.3.0 remains compatible.

## 0.3.0

### Owner console

- Follow MCP traffic from an API key to a host and service on the live
  **Access map**. Expand the **Request log** to see a timeline of calls and
  outcomes. Use the dashboard and **Events** to investigate failed requests,
  authentication failures and denied calls. Choose a light, dark or system theme.
- Manage per-tool **Allow**, **Ask** and **Deny** rules under **API & Permissions**.
  Switching from Full to Custom access starts with the host's reported local
  permissions. Review the proposed grants before saving.
- This stable release includes the one-time approvals introduced in 0.2.1.
  Enable trust separately for each app and host. An Ask call requires a
  compatible app that presents the confirmation to a person.
- Open the server root in a browser to reach the console. Use `/mcp` for new
  chat connections. Existing MCP connections at `/` remain supported.

### Client updates

- **Hosts** shows the connected client version and can check for a newer
  stable release. Confirm an update to let the idle host verify the signed
  manifest, check its download, validate the profile and keep a versioned
  backup. The console checks the version after reconnection.
- Back up the database and client profiles. Upgrade the server first.
  Clients older than 0.3.0 need one [manual update](docs/guide.md#update-or-remove-a-packaged-client)
  before they can accept updates from the console.

### Shell and diagnostics

- Separate commands with `;` in a single call. Each command gets its own
  access check. Use `grep -i` and `grep -Ei` in pipelines and request
  `--help` after arguments.
- Use [MINSH Verify](tools/minsh-verify/README.md) to compare tool calls,
  errors, latency and reported token usage across models or client builds
  through stdio or Streamable HTTP.

## 0.2.1 (prerelease)

The host can now ask for confirmation before an MCP tool runs. For example,
allow a mail search, ask before sending a message and deny deletion.

- Set **Allow**, **Ask** or **Deny** for each tool in the host configuration
  and narrow access per API key in the owner console. The stricter rule wins.
- **Ask** keeps tool help visible. A compatible MCP app can request one-time
  approval for the specific call, including a background job. Declining,
  cancelling, losing access or missing the deadline prevents execution.
- For remote calls, enable **Trust this app to confirm Ask calls** separately
  for each key and host. It defaults to off, even with Full access. Only
  trust an app that presents the request to a person. Check the original
  arguments before approving because the form hides their values.
- Update both server and host client. Back up the server database before
  upgrading. The server adds a trust flag to existing host grants.

See the [confirmation guide](docs/guide.md#confirm-an-ask-call-in-the-chat).

## 0.2.0

A chat can now look up an invoice on a host without gaining access to the
bank connector on that same machine. The host sets the maximum permissions.
Each API key can narrow them further.

### Owner console and access control

- Expand **Hosts → Resources** to see a connected client's OS, architecture,
  read-only folders, path rules, MCP services and individual tools. Expand only
  the services you need. The console uses the client's inventory without
  browsing files or starting providers.
- Expand a key under **API keys → Active keys**. Choose **Custom access**
  for individual tools and folder operations, or **Full access** for all
  current and future resources permitted locally. Saving Full access replaces
  that host's custom rules. New host selections default to Custom access.
- Review seven-day activity by host and service, recent access changes and
  inline help. Revoke a host to disconnect it and remove its key assignments.
  You can then delete the revoked entry.
- Use local `minsh chmod` or TOML rules to restrict paths, text search,
  image and PDF reads, and individual MCP tools. The remote client reloads
  local policy and reconnects. Restart standalone stdio sessions manually.
- Restrictions apply to discovery, tool help, execution, pipelines and
  background jobs. Changing a key's grant on one host invalidates its old
  job paths and listing cursors there. Other hosts keep their own histories.

### Virtual shell

- Commands and pipelines return compact text by default. Append `--json`
  for structured results. Filters still receive structured data internally.
  Images remain native MCP content. Updated command help and `AGENTS.md`
  explain the output modes.
- Sort `ls` by size or time, display human-readable sizes, list recursively,
  and limit `tree` depth or show directories only. Filter `find` by name
  without case sensitivity, type, depth, size or modification time.
- Use `find -exec` on complete results from one filesystem mount with
  built-in text readers only. It cannot run host programs or MCP tools.
- Search with `grep` using case-insensitive, inverted, count, filename and
  context modes. Use numbered lines with `cat -n` and `--format png` for PDF
  page images. Read files with `head`, `tail` and `wc`, transform output with
  read-only `sed`, compare two files with `diff`, and use the new sorting,
  counting and duplicate-handling options in pipelines.

### Installation, diagnostics and dependencies

- The cross-platform installer supports `--update`. It verifies the pinned
  binary, validates the default profile and retains the old executable for
  rollback. It preserves configuration and enrollment. Stop the client
  before switching and restart it afterwards.
- `minsh service status` separates service and tunnel state. It reports the
  running build, PID, executable and config paths, host, server origin,
  process uptime, connected time and last error category when available.
  `minsh status` also reports the detached client separately.
- Linux service commands can locate the current user's systemd bus when
  session variables are absent. They check ownership and permissions and
  preserve explicit session settings.
- Updated the locked Python dependencies to MCP 1.30.0, PyJWT 2.15.0 and
  certifi 2026.10.18. The client includes the Windows profile, job locking
  and file access fixes from client 0.1.1.
- The README follows a payment check across three hosts, with a video,
  the agent's commands and sample responses. The guide shows the new
  resource tree, key controls, service diagnostics and update procedure.

## Client 0.1.1

- Use one [installer](README.md#install-the-client) for Linux, macOS and
  Windows on x64 or ARM64. Each binary has a pinned SHA-256 checksum.
- Windows now checks profile permissions with access control lists, locks
  the job store and reads shared files through directory handles.
- The server stays at 0.1.0. Existing Linux and macOS clients can stay on 0.1.0.

## 0.1.0

### First self-hosted release

- MINSH (Machine Intelligence Shell) is licensed under Apache-2.0.
  Run `minsh --licenses` to read the client notices offline.

- One owner manages passkeys, host approvals and per-integration API keys.
  Remote MCP consumers connect over Streamable HTTP with a bearer key.
- The Go client exposes read-only directories and selected tools from
  local stdio MCP services through one `minsh` tool. It supports text,
  images, PDF pages, search, pipelines and per-key background jobs.
  The built-in `jq` filter can select array elements and table columns
  with zero-based indexes such as `.rows[][0]`.
- The Linux server can run from a Docker Compose package or a native
  installation. The Linux client supports foreground and systemd user mode.
- Filesystem paths cannot launch programs, including through pipelines or
  background jobs. Only registered tools are callable by path.
- Maintainers can prepare and verify an OpenSSH-signed manifest that
  covers the server archive, clients, installer, source and Git revision.

### Upgrading an earlier MINSH installation

- Back up the database offline. Keep the existing profile and client state.
  Follow the [upgrade instructions](docs/guide.md#upgrade-from-earlier-minsh-builds).
- Revoking a host now removes all of its chat assignments. Startup clears
  old assignments for hosts that remain revoked. After re-enrollment,
  grant access to the intended API keys again. Previously issued job paths
  and cursors remain invalid.
- After installing the new Linux client, refresh its managed unit with
  `minsh service install`. Status 77 stops automatic retries after rejected
  tunnel credentials. A temporary network outage still triggers reconnection.

### Compatibility

OAuth-only chat integrations cannot connect directly. Start a fresh MINSH
installation when moving from MCP Mux. Keep the old database separate.
Linux amd64 is the tested release target. A macOS arm64 build is available
for testing. Windows installation is outside this release.
