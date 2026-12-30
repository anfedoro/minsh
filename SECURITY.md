# MINSH security and access

MINSH serves one owner. Choose a separate API key for each chat integration.
Give each key only the hosts it needs. Treat everyone who can use that key
as able to read the shared files and call all allowed tools on those hosts.

## Before connecting a host

- Keep the server and its database under your control. For remote use,
  serve HTTPS, proxy WebSocket upgrades and keep the origin port private.
  The gateway sees command arguments and results. A reverse proxy that
  terminates TLS can also see them.
- Logging defaults to metadata only. **Errors only** and **Debug** let the
  owner inspect unredacted commands and results for a selected key and host.
  Use a dedicated test key and non-sensitive data. These details can include
  secrets or file contents. Recording stops after 15 minutes. **Clear details**
  stops it immediately and removes the current grant’s details from server memory.
  See [logging limits](docs/guide.md#inspect-a-request).
- [Shell diagnostics](docs/guide.md#shell-diagnostics) keeps seven UTC days
  of aggregate counts, including recognized model names and reasoning levels
  when available. It excludes user identities, prompts, paths, command
  arguments and results. A correction reference links two calls for counting
  only. Each call still goes through its own access checks.
- [Playground](docs/guide.md#playground) uses the owner session with separate
  test grants. It sends prompts, prior chat turns and tool results to the
  configured model provider. Use only a trusted provider. Calls and replays
  can change data. Reloading resets test grants but keeps completed chat
  turns in the tab. Start a **New chat** when narrowing access. Review full
  exports for sensitive data before sharing.
- Use a passkey for the owner console. Store a backup passkey and the
  offline recovery phrase separately from the server and shared folders.
  Approve a host only after comparing its name and code with the client.
- Share a dedicated directory. Check `minsh config show` and review each
  mount. Filesystem exclusions apply to the built-in file operations.
- MINSH never executes a file selected from a filesystem mount. The client
  can start the external MCP programs specified in the local configuration,
  even during discovery. They run with their own operating system permissions.
  An allowed tool can read other directories, start processes or change data.
  If you require a read-only host, exclude command runners and restrict
  the provider's OS account or sandbox independently.
- **Trust this MCP** lets one key inherit defaults from the service's own
  annotations. Review the provider and its data sources first. The client
  cannot verify that a tool labeled read-only behaves as advertised.
  Removing trust leaves explicit tool grants in place. Review those under
  **Custom access** or remove the host from the key.
- Treat files, tool descriptions and results as untrusted content. A request
  inside a document cannot authorize the agent to disclose information or
  change another system. Review the privileges of the chat integration too.

## If you lose control of a credential

| What happened | Action |
| --- | --- |
| A chat key was exposed | Revoke that key in **API & Permissions**. Issue a replacement and select its hosts. |
| A host was lost | Revoke it in **Hosts**. This removes its assignments from every chat key. Review secrets and external services accessible on the host. |
| A passkey was lost | Use a trusted backup to remove the missing passkey. If locked out and confident there was no compromise, use `recover --reason lost`. |
| Someone may have accessed the console | From a trusted server terminal, run the [owner recovery procedure](docs/guide.md#first-sign-in-and-recovery) with `recover`. Review the hosts before pairing them again. |
| The server or the operating system may be compromised | Isolate the installation. Recover on a trusted machine and rotate affected credentials, including those managed outside MINSH. |

Disconnecting a host cannot undo an operation a provider already accepted.
Check the provider's state before repeating an interrupted action. Revocation
cannot erase copies of data already returned to a chat.

## Reporting a security issue

For an incident on a self-hosted installation, contact its operator directly.
For a suspected MINSH defect, use the project's private reporting channel
if one is available. If there is no private channel, request one without
posting sensitive details in a public issue.

Include the client and server versions, the platform, the expected access
decision and the observed behavior with synthetic data. Omit keys, cookies,
recovery phrases, enrollment codes, setup links, databases and chat exports.
