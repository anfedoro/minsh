"""Assemble trusted MINSH build outputs or verify a signed distribution."""

import argparse
import hashlib
import json
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
from pathlib import Path

from deploy.build import MANIFEST
from deploy.package_server import (
    digest,
    image_id,
    image_labels,
    prepare,
    write_bundle_files,
)
from deploy.verify import (
    check_installer,
    check_metadata,
    inspect_release,
    pinned_command,
)

SUMS = "RELEASE.sha256"
SERVER = "minsh-server.tar.gz"


def check_commit(source, commit):
    """Require the complete public Git tree to match the source archive."""
    if not re.fullmatch(r"[a-f0-9]{40}|[a-f0-9]{64}", commit):
        raise ValueError("Expected a full Git commit ID")
    git = ["git", "--no-replace-objects"]
    if subprocess.check_output([*git, "cat-file", "-t", commit]) != b"commit\n":
        raise ValueError("Expected a commit")
    tree = subprocess.check_output([*git, "ls-tree", "-rz", commit])
    check_tree(source, tree, "sha1" if len(commit) == 40 else "sha256")


def check_tree(source, tree, algo):
    blobs = {}
    for entry in tree.split(b"\0"):
        if not entry:
            continue
        header, name = entry.split(b"\t", 1)
        mode, kind, oid = header.split()
        if kind != b"blob" or mode not in (b"100644", b"100755"):
            raise ValueError("Expected regular files in the release commit")
        path = name.decode("utf-8", "surrogateescape")
        blobs[path] = (int(mode, 8) & 0o777, oid.decode())
    with tarfile.open(source) as archive:
        paths = archive.extractfile(MANIFEST).read().decode().splitlines()
        if (
            MANIFEST not in paths
            or paths != sorted(set(paths))
            or archive.getnames() != paths
        ):
            raise ValueError("Unexpected source manifest")
        if blobs.keys() != set(paths):
            raise ValueError("Release commit file list differs from source manifest")
        for member in archive:
            if not member.isfile():
                raise ValueError("Expected regular source files")
            data = archive.extractfile(member).read()
            oid = hashlib.new(algo, f"blob {len(data)}\0".encode() + data).hexdigest()
            if blobs[member.name] != (member.mode, oid):
                raise ValueError(f"Source differs from commit: {member.name}")


def check_server(release, server, tmp):
    """Recreate the expected bundle from the same source, wheel and saved image."""
    tag, meta, wheel_sha, templates = prepare(release, tmp / "context")
    bundle = tmp / "expected"
    bundle.mkdir()
    image = bundle / "minsh-server.tar"
    with tarfile.open(server, "r:gz") as archive:
        members = archive.getmembers()
        if any(not entry.isfile() for entry in members):
            raise ValueError("Expected regular server files")
        with image.open("xb") as dest:
            shutil.copyfileobj(archive.extractfile(image.name), dest)
        identity = image_id(image, tag, image_labels(meta, wheel_sha))
        write_bundle_files(bundle, tag, meta, wheel_sha, templates, identity)
        if archive.getnames() != sorted(p.name for p in bundle.iterdir()):
            raise ValueError("Unexpected server files")
        for member in members:
            if (
                member.name != image.name
                and archive.extractfile(member).read()
                != (bundle / member.name).read_bytes()
            ):
                raise ValueError(f"Server package mismatch: {member.name}")
    return image


def namespace(version, snapshot):
    if not re.fullmatch(r"[a-zA-Z0-9.+-]+", version):
        raise ValueError("Invalid version")
    return f"minsh-{'snapshot' if snapshot else 'release'}-{version}"


def manifest(directory):
    entries = []
    for path in sorted(directory.iterdir()):
        if (
            path.is_symlink()
            or not path.is_file()
            or not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_.+-]*", path.name)
        ):
            raise ValueError("Unexpected distribution entry")
        if path.name not in {SUMS, SUMS + ".sig"}:
            entries.append(f"{digest(path)}  {path.name}\n")
    return "".join(entries).encode("ascii")


def assemble(release, server, output, commit):
    if (
        output.exists()
        or output.is_symlink()
        or output.resolve().is_relative_to(release.resolve())
    ):
        raise ValueError("Use a new distribution directory outside the release")
    if server.is_symlink() or not server.is_file():
        raise ValueError("Expected a regular server archive")
    inspect_release(release)
    with tempfile.TemporaryDirectory(dir=output.parent) as temp:
        tmp = Path(temp)
        stage = tmp / "distribution"
        shutil.copytree(release, stage, symlinks=True)
        meta, _ = inspect_release(stage)
        check_installer(stage)
        if commit:
            check_commit(stage / meta["source"], commit)
        package = tmp / SERVER
        shutil.copyfile(server, package)
        check_server(stage, package, tmp)
        package.rename(stage / SERVER)
        (stage / "REVISION").write_text((commit or "snapshot") + "\n", encoding="ascii")
        (stage / SUMS).write_bytes(manifest(stage))
        stage.rename(output)
    return namespace(meta["version"], not commit)


def verify(directory, signers, version, commit):
    """Verify before parsing any downloaded metadata or opening any archive."""
    sums = directory / SUMS
    signature = directory / (SUMS + ".sig")
    if signers.resolve().is_relative_to(directory.resolve()):
        raise ValueError("Use an independently trusted allowed signers file")
    for path in (sums, signature):
        if path.is_symlink() or not path.is_file() or path.stat().st_size > 65536:
            raise ValueError("Expected a regular manifest and signature")
    data = sums.read_bytes()
    subprocess.run(
        [
            "ssh-keygen",
            "-Y",
            "verify",
            "-f",
            str(signers.resolve(strict=True)),
            "-I",
            "minsh",
            "-n",
            namespace(version, not commit),
            "-s",
            str(signature),
        ],
        input=data,
        stdout=sys.stderr,
        check=True,
    )
    if manifest(directory) != data:
        raise ValueError("Distribution contents differ from the signed manifest")
    if (directory / "REVISION").read_text() != (commit or "snapshot") + "\n":
        raise ValueError("Unexpected revision")
    meta = json.loads((directory / "release.json").read_bytes())
    if meta["version"] != version:
        raise ValueError("Unexpected version")
    hashes = {
        name: sha
        for sha, name in (line.split() for line in data.decode("ascii").splitlines())
    }
    extra = {SERVER, "REVISION", "SHA256SUMS"}
    if not extra <= hashes.keys():
        raise ValueError("Incomplete distribution")
    packaged = {name: sha for name, sha in hashes.items() if name not in extra}
    check_metadata(meta, packaged)
    check_installer(directory)
    expected = "".join(f"{sha}  {name}\n" for name, sha in packaged.items())
    if (directory / "SHA256SUMS").read_bytes() != expected.encode("ascii"):
        raise ValueError("Inconsistent client checksums")
    return hashes


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="action", required=True)
    source_check = commands.add_parser("check-source")
    source_check.add_argument("release", type=Path)
    source_check.add_argument("--commit", required=True)
    build = commands.add_parser("prepare")
    build.add_argument("release", type=Path)
    build.add_argument("server", type=Path)
    build.add_argument("output", type=Path)
    check = commands.add_parser("verify")
    check.add_argument("directory", type=Path)
    check.add_argument("--signers", type=Path, required=True)
    check.add_argument("--version", required=True)
    check.add_argument(
        "--client-url", help="Print a pinned install command after verification."
    )
    check.add_argument(
        "--stage",
        action="store_true",
        help="Download the client without running setup.",
    )
    for command in (build, check):
        source = command.add_mutually_exclusive_group(required=True)
        source.add_argument("--commit")
        source.add_argument("--snapshot", action="store_true")
    args = parser.parse_args()
    if args.action == "check-source":
        meta, _ = inspect_release(args.release)
        check_commit(args.release / meta["source"], args.commit)
        print("Source paths, contents and file modes match the release commit.")
        return
    if not args.snapshot and not re.fullmatch(
        r"[a-f0-9]{40}|[a-f0-9]{64}", args.commit
    ):
        parser.error("Use a full commit ID or --snapshot")
    if args.action == "prepare":
        domain = assemble(args.release, args.server, args.output, args.commit)
        print(f"Prepared {args.output / SUMS}. OpenSSH signature namespace: {domain}")
    else:
        if args.stage and not args.client_url:
            parser.error("--stage requires --client-url")
        hashes = verify(args.directory, args.signers, args.version, args.commit)
        if args.client_url:
            print(
                pinned_command(
                    args.client_url,
                    hashes["install-client.sh"],
                    hashes["SHA256SUMS"],
                    stage=args.stage,
                )
            )
        else:
            print("Signature, revision and file checksums match.")


if __name__ == "__main__":
    main()
