"""Verify a trusted local MINSH build. Full verification executes the package."""

import argparse
import hashlib
import json
import os
import platform
import re
import shlex
import subprocess
import tarfile
import tempfile
import zipfile
from pathlib import Path


def checksums(directory):
    paths = sorted(directory.iterdir())
    if any(p.is_symlink() or not p.is_file() for p in paths):
        raise ValueError("Expected regular files only")
    actual = {}
    for p in paths:
        if p.name != "SHA256SUMS":
            with p.open("rb") as f:
                actual[p.name] = hashlib.file_digest(f, "sha256").hexdigest()
    expected = "".join(f"{digest}  {name}\n" for name, digest in actual.items())
    if (directory / "SHA256SUMS").read_bytes() != expected.encode("ascii"):
        raise ValueError("Package checksum or file list mismatch")
    return actual


def check_metadata(meta, sums):
    version, platforms = meta["version"], meta["platforms"]
    if (
        not re.fullmatch(r"[a-zA-Z0-9.+-]+", version)
        or not platforms
        or platforms != sorted(set(platforms))
        or set(platforms) - {"linux/amd64", "darwin/arm64"}
    ):
        raise ValueError("Invalid version or platforms")
    source = f"minsh-{version}.tar.gz"
    wheel = f"minsh_server-{version}-py3-none-any.whl"
    expected = {"release.json", "install-client.sh", source, wheel}
    expected.update("minsh-" + p.replace("/", "-") for p in platforms)
    if (
        set(sums) != expected
        or meta["source"] != source
        or meta["source_sha256"] != sums[source]
    ):
        raise ValueError("Release metadata mismatch")
    return wheel


def inspect_release(directory):
    sums = checksums(directory)
    meta = json.loads((directory / "release.json").read_bytes())
    wheel = check_metadata(meta, sums)
    with zipfile.ZipFile(directory / wheel) as z:
        if z.read("minsh_server/source.sha256") != (
            meta["source_sha256"] + "\n"
        ).encode("ascii"):
            raise ValueError("Wheel source identity mismatch")
    return meta, directory / wheel


def validate_url(url):
    if not re.fullmatch(
        r"https://[a-zA-Z0-9.-]+(?::[0-9]+)?(?:/[a-zA-Z0-9._+~-]+)*/?", url
    ) or any(part in {".", ".."} for part in url.split("/")):
        raise ValueError(
            "Use an HTTPS release directory without credentials or URL parameters"
        )


def check_installer(directory):
    if (
        b"# MINSH download protocol 1\n"
        not in (directory / "install-client.sh")
        .read_bytes()
        .splitlines(keepends=True)[:3]
    ):
        raise ValueError("Installer does not support verified downloads")


def client_command(directory, url, *, stage=False):
    """Create the command on the trusted build machine, before uploading assets."""
    validate_url(url)
    inspect_release(directory)
    check_installer(directory)
    with (directory / "SHA256SUMS").open("rb") as f:
        manifest = hashlib.file_digest(f, "sha256").hexdigest()
    installer = checksums(directory)["install-client.sh"]
    return pinned_command(url, installer, manifest, stage=stage)


def pinned_command(url, installer, manifest, *, stage=False):
    validate_url(url)
    if not all(re.fullmatch(r"[a-f0-9]{64}", s) for s in (installer, manifest)):
        raise ValueError("Invalid installer or manifest digest")
    # Keep stdin attached to the terminal. Only interpret the script after
    # hashing the complete download, then remove it before the wizard starts.
    bootstrap = """set -eu
f=$(mktemp "${TMPDIR:-/tmp}/minsh.XXXXXXXX")
trap 'rm -f "$f"' EXIT
trap 'exit 1' HUP INT TERM
curl -q --proto =https --proto-redir =https -fsSL --connect-timeout 15 --max-time 60 -o "$f" "$1/install-client.sh"
if command -v sha256sum >/dev/null 2>&1; then d=$(sha256sum < "$f"); else d=$(shasum -a 256 < "$f"); fi
if [ "${d%% *}" != "$2" ]; then echo "MINSH installer checksum mismatch." >&2; exit 1; fi
s=$(cat "$f")
rm -f "$f"
trap - EXIT HUP INT TERM
exec sh -c "$s" minsh-install "$4" "$1" "$3" """
    return shlex.join(
        [
            "sh",
            "-c",
            "; ".join(bootstrap.strip().splitlines()),
            "minsh-bootstrap",
            url.rstrip("/"),
            installer,
            manifest,
            "--stage" if stage else "--setup",
        ]
    )


def tool_environment():
    """Keep local toolchain and cache paths without copying the login environment."""
    names = (
        "HOME", "PATH", "USER", "LOGNAME", "TMPDIR", "LANG", "LC_ALL", "LC_CTYPE",
        "XDG_CACHE_HOME", "UV_CACHE_DIR", "UV_PYTHON_INSTALL_DIR", "UV_OFFLINE",
        "GOROOT", "GOPATH", "GOCACHE", "GOMODCACHE", "GOTMPDIR", "GOTOOLCHAIN",
        "SDKROOT", "DEVELOPER_DIR", "MACOSX_DEPLOYMENT_TARGET",
        "SSL_CERT_FILE", "SSL_CERT_DIR",
    )
    env = {name: os.environ[name] for name in names if name in os.environ}
    if os.getenv("GOPROXY") == "off":
        env["GOPROXY"] = "off"
    env["GOWORK"] = "off"
    return env


def native_platform():
    native = {
        "Linux": {"x86_64": "linux-amd64"},
        "Darwin": {"arm64": "darwin-arm64"},
    }.get(platform.system(), {}).get(platform.machine())
    if not native:
        raise ValueError("Unsupported native platform")
    return native


def verify(directory, root, *, previous=None, systemd=False, codebase=None):
    meta, wheel = inspect_release(directory)
    native = native_platform()
    if native.replace("-", "/") not in meta["platforms"]:
        raise ValueError("Full verification needs a native client")
    binary = directory / f"minsh-{native}"
    with tarfile.open(directory / meta["source"]) as archive:
        if not all(m.isfile() for m in archive):
            raise ValueError("Expected regular source files")
        archive.extractall(root, filter="data")
    out = root / "dist/rebuilt"
    env = tool_environment()
    env["UV_LINK_MODE"] = "copy"
    test_settings = dict(
        MINSH_TEST_BINARY=str(binary),
        MINSH_TEST_RELEASE=str(directory),
    )
    if codebase is not None:
        if native != "linux-amd64" or not (root / "tests/test_codebase.py").is_file():
            raise ValueError(
                "Codebase verification requires Linux amd64 and the Codebase test"
            )
        test_settings["MINSH_TEST_CODEBASE"] = str(codebase.resolve(strict=True))
    if systemd:
        if native != "linux-amd64" or os.getuid() == 0:
            raise ValueError(
                "Service verification requires an unprivileged Linux amd64 session"
            )
        if not (root / "tests/test_systemd.py").is_file():
            raise ValueError("Target snapshot lacks the systemd test")
        test_settings["MINSH_TEST_SYSTEMD"] = "1"
        for key in ("XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"):
            if key in os.environ:
                test_settings[key] = os.environ[key]
    if previous is not None:
        prior, _ = inspect_release(previous)
        if native != "linux-amd64" or "linux/amd64" not in prior["platforms"]:
            raise ValueError("Rollback verification requires Linux amd64 packages")
        if prior["source_sha256"] == meta["source_sha256"]:
            raise ValueError("Rollback verification requires distinct builds")
        if not (root / "tests/test_rollback.py").is_file():
            raise ValueError("Target snapshot lacks the rollback test")
        test_settings["MINSH_TEST_PREVIOUS_RELEASE"] = str(previous.resolve(strict=True))

    def run(*cmd, cwd=root, capture=False, **settings):
        return subprocess.run(
            cmd,
            cwd=cwd,
            env=env | settings,
            check=True,
            text=True,
            stdout=subprocess.PIPE if capture else None,
        ).stdout

    run(
        "./deploy/build.sh",
        MINSH_DIST_DIR=str(out),
        MINSH_PLATFORMS=" ".join(meta["platforms"]),
    )
    if checksums(out) != checksums(directory):
        raise ValueError("Rebuilt packages differ")
    print("Rebuilt packages match", flush=True)
    run("uv", "sync", "--locked", "--no-install-project")
    run("uv", "pip", "install", "--no-deps", str(wheel))
    identity = f"{meta['version']} (source sha256:{meta['source_sha256']})"
    for exe, name in [(binary, "minsh"), (".venv/bin/minsh-server", "minsh-server")]:
        if (
            " ".join(run(exe, "--version", capture=True).split())
            != f"{name} {identity}"
        ):
            raise ValueError(f"{name} source identity mismatch")
    print(f"Verified both native identities: {identity}", flush=True)
    run("go", "test", "-count=1", "./...", cwd=root / "client")
    run("go", "vet", "./...", cwd=root / "client")
    run(
        "go",
        "test",
        "-race",
        "-count=1",
        "./stdio/shell",
        "./stdio/internal/filesystem",
        "./internal/model",
        "./internal/runtime",
        "./internal/doctor",
        cwd=root / "client",
    )
    run(
        ".venv/bin/python",
        "-B",
        "-m",
        "pytest",
        "-q",
        "-p",
        "no:cacheprovider",
        "--tb=short",
        "--show-capture=no",
        **test_settings,
    )


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    action = parser.add_mutually_exclusive_group()
    action.add_argument(
        "--check-only",
        action="store_true",
        help="Only inspect checksums and metadata, without running the build.",
    )
    action.add_argument(
        "--previous",
        type=Path,
        help="Also execute this trusted previous release to test upgrade and rollback on Linux amd64.",
    )
    action.add_argument(
        "--client-url",
        help="Print a pinned install command for an HTTPS release directory without executing the package.",
    )
    parser.add_argument(
        "--systemd",
        action="store_true",
        help="Exercise a real service in a private Linux user manager during full verification.",
    )
    parser.add_argument(
        "--codebase",
        type=Path,
        metavar="BINARY",
        help="Exercise user guide examples using a trusted local Codebase Memory binary on Linux amd64.",
    )
    parser.add_argument(
        "--stage",
        action="store_true",
        help="Generate a download-only command for a new binary directory.",
    )
    args = parser.parse_args()
    directory = args.directory.resolve(strict=True)
    if args.stage and not args.client_url:
        parser.error("--stage requires --client-url")
    if args.systemd and (args.check_only or args.client_url):
        parser.error("--systemd requires full verification")
    if args.codebase and (args.check_only or args.client_url):
        parser.error("--codebase requires full verification")
    if args.client_url:
        print(client_command(directory, args.client_url, stage=args.stage))
    elif args.check_only:
        inspect_release(directory)
        print("Checksums and metadata match")
    else:
        with tempfile.TemporaryDirectory(prefix="minsh-verify-") as tmp:
            verify(
                directory,
                Path(tmp),
                previous=args.previous,
                systemd=args.systemd,
                codebase=args.codebase,
            )
