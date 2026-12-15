# Changelog

## 0.2.0 (unreleased)

- Inspect each host's resources, expand MCP tools, manage per-key folder
  and tool permissions, review activity and delete revoked hosts.
- Use compact replies or request structured results with `--json`.
  Read specific lines and render PDF pages as PNG images.
- Check the running client and tunnel separately with `minsh service status`.
  Linux service commands can locate the user's bus when session variables
  are missing.
- Update a packaged client with `install --update`. The installer validates
  the default profile and keeps the previous executable for rollback.
- Update the server's locked MCP, PyJWT and certifi dependencies.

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
