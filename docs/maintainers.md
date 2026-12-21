# MINSH maintainer guide

Run these commands from the repository root.

## Verification

The build takes its inputs from [the public source manifest](../deploy/source-files.txt).
The [GitHub workflow](../.github/workflows/check.yml) checks that the tracked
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
the Codebase examples in the [user guide](guide.md#command-examples) through the packaged stdio client. The test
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
The [v0.1.0 release notes](https://github.com/anfedoro/minsh/releases/tag/v0.1.0) include the public signing key. Obtain the expected version,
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
listed under [New host](guide.md#new-host).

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

### Publish the server image

Attach the entire signed distribution, including `minsh-server.tar.gz`, to
a draft server release before publishing it. Use a stable `vX.Y.Z` tag
pointing to the signed commit. Publish from the GitHub UI or your authenticated
release CLI. The [server workflow](../.github/workflows/publish-server.yml)
runs on release publication. Normal pushes, client tags and prereleases
do not publish images. A release created with another workflow's default
`GITHUB_TOKEN` needs a manual dispatch.

The workflow verifies the signed file set against
[`deploy/release-signers`](../deploy/release-signers), checks the revision,
compares the source with the Git tree and validates the server bundle.
When rotating the signing key, review the new public key independently
before updating the trusted signer file. Keep the private key offline.
To rehearse verification with a local tag and its downloaded assets,
without Docker or registry credentials, run

```sh
python3.14 -m deploy.publish_server v0.3.4 --check dist/download
```

GitHub Actions loads the signed Linux amd64 image and pushes it using
the repository's temporary token with `packages: write`. It checks the
remote config digest against the saved image ID. A conflicting version
tag stops publication. Only the server release marked **Latest** can
update `ghcr.io/anfedoro/minsh-server:latest`. A registry manifest digest
and a Docker image ID identify different objects.

On the first publication, open **Packages → minsh-server → Package settings**
on GitHub and change visibility to **Public** for anonymous pulls. Confirm
the version tag works without credentials before advertising it. To retry
or publish a previously signed release, use **Actions → Publish MINSH Server
→ Run workflow** on `main` and enter its server tag, for example `v0.3.4`.
The workflow leaves the original release assets intact.

## MINSH Verify

[MINSH Verify](../tools/minsh-verify/README.md) runs one prompt against a
Chat Completions model with tool calling. The agent discovers MCP tools,
runs the model's calls in order and returns their results to the model.
It accepts text and structured results. Use a test profile or a restricted
key. Allowed operations run immediately. The agent grants no approvals.

From the repository root, set `MODEL` to the model ID. The default model
endpoint is `http://127.0.0.1:8000/v1`. Override it with `--base` or
`MODEL_BASE` and set `MODEL_API_KEY` if required. The script declares its
own dependencies for `uv`.

Run the local client directly with a separate test profile and state directory.
This path works without a MINSH server.

```sh
uv run tools/minsh-verify/verify.py --stdio 'minsh --config /path/to/test.toml --state-dir /path/to/test-state stdio' --prompt 'Use MINSH to list available hosts.'
```

To include the gateway, set `MCP_TOKEN` to a test API key and point the agent
at your local server. The server must accept the requested host and port.

```sh
uv run tools/minsh-verify/verify.py --mcp http://localhost:3600/mcp --file prompt.txt
uv run tools/minsh-verify/verify.py --report tools/minsh-verify/runs/*.jsonl
```

Each run starts a new conversation. The final answer goes to stdout.
The JSONL log records tool names, time, response sizes, errors and model
usage. Cached input is part of total input. A completed run does not
establish answer quality. Compare the answer with the expected result.
The default log directory is `runs/` beside the script. Keep `--trace`
logs private because they include raw tool arguments and results.
The report also accepts Open WebUI chat exports and counts all branches.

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

## Standalone clients

The [client download](https://github.com/anfedoro/minsh/releases/tag/client-v0.3.4)
contains the cross-platform installer, six binaries and a separate signed
manifest. Keep these files outside the matching server distribution.
The short commands in the README trust the installer from the project's
main branch. The installer checks a fixed SHA-256 for the selected binary.
For independent verification, obtain the trusted signing key as described
[above](#signed-distributions) and download the installer, `SHA256SUMS`
and `SHA256SUMS.sig` to an empty directory.

```sh
ssh-keygen -Y verify -f "$HOME/.config/minsh-release/allowed_signers" \
  -I minsh -n minsh-clients-0.3.4 -s SHA256SUMS.sig < SHA256SUMS
grep '  install$' SHA256SUMS | sha256sum -c -
```

On macOS, use `shasum -a 256 -c -` in the last step. On Windows,
use `ssh-keygen` in Command Prompt for input redirection, then compare
`Get-FileHash .\install` in PowerShell with the signed installer hash.
Stop if either check fails. Run `sh ./install --stage` on Linux or macOS,
or `& ([scriptblock]::Create((Get-Content -Raw .\install))) --stage` in
PowerShell to download without enrollment. Omit `--stage` for a new host.

To reproduce client 0.3.4, run the following in a current checkout on
Linux with Python 3.14 and Go 1.27.1. The repository must contain the
client release commit. Use a fresh output directory.

```sh
set -eu
commit=$(git rev-parse --verify "client-v0.3.4^{commit}")
mkdir -p dist
mkdir dist/client-src
git archive "$commit" | tar -xf - -C dist/client-src
python3.14 - <<'PYTHON'
from pathlib import Path
from deploy.build import source_archive
source_archive(Path("dist/client-src").resolve(), Path("dist/minsh-client-0.3.4.tar.gz"))
PYTHON
python3.14 -m deploy.build_clients dist/minsh-client-0.3.4.tar.gz dist/clients \
  --version 0.3.4 --commit "$commit"
```

The builder compares the complete archive with the Git tree, builds six
clients and fills in the release URLs and binary hashes in a copy of
the current installer. Compare the output with the signed manifest.
When building from a signed server release instead, pass its directory
as the first argument and supply `--signers` with the trusted signer file.

For a new client release, review the installer and manifest, then sign
`SHA256SUMS` in the `minsh-clients-VERSION` namespace. Publish the assets
separately, keep the server release marked Latest and copy the verified
installer to `install` on main. The [installer workflow](../.github/workflows/install.yml)
tests each target with a local profile and no enrollment.

### Keep older clients updatable

The owner console uses the existing authenticated host connection. Preserve
the v3 handshake and `client.updates = 1` independently of MCP permissions.
The client can accept maintenance alone when the server acknowledges
`updates = 1` without agreeing on a permissions version. Preserve the
`client_update` request with an empty target for checks and the exact
confirmed version for installation, and the matching `client_update_result`.
Keep this path exclusive to owner sessions.

Publish signed client assets before changing the single `base=` line of
`install` on main. Clients read this line as data, then verify the signed
manifest using the embedded release key. Keep the GitHub location, asset
names and signature namespace stable. Plan a trust transition before rotating
the signing key. Keep `--version` and `--config FILE --state-dir DIR config
validate` compatible with older clients. On Windows the new binary must
also support `--resume-updated-service`.

From `client/`, use `MINSH_TEST_UPDATE_CHANNEL=1 go test -count=1 ./internal/update`
to check the public version and signed manifest without installing a release.
