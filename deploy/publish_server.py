"""Verify a signed MINSH release and promote its saved image on a GitHub runner."""

import argparse
import json
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

from deploy.distribution import SERVER, check_commit, check_server, verify

SIGNERS = Path(__file__).with_name("release-signers")
IMAGE = "ghcr.io/anfedoro/minsh-server"


def version_for(tag):
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", tag):
        raise ValueError("Expected a stable server release tag vX.Y.Z")
    return tag[1:]


def verified_image(assets, version, commit, tmp):
    hashes = verify(assets, SIGNERS, version, commit)
    packages = tmp / "packages"
    packages.mkdir(parents=True)
    for name in hashes.keys() - {SERVER, "REVISION"}:
        shutil.copyfile(assets / name, packages / name)
    check_commit(packages / f"minsh-{version}.tar.gz", commit)
    image = check_server(packages, assets / SERVER, tmp)
    metadata = json.loads(image.with_name("server.json").read_bytes())
    return image, metadata["image_id"]


def remote_id(ref):
    result = subprocess.run(
        ["docker", "buildx", "imagetools", "inspect", "--raw", ref],
        check=False,
        capture_output=True,
        text=True,
    )
    if result.returncode:
        # Only an absent manifest authorizes creating a version tag.
        if result.stderr.strip().endswith(f"{ref}: not found"):
            return None
        raise RuntimeError(result.stderr.strip())
    return json.loads(result.stdout)["config"]["digest"]


def push(ref, identity):
    subprocess.run(["docker", "image", "tag", identity, ref], check=True)
    subprocess.run(["docker", "image", "push", ref], check=True)
    if remote_id(ref) != identity:
        raise ValueError(f"Published image differs from the signed bundle: {ref}")


def publish(tag, identity):
    ref = f"{IMAGE}:{version_for(tag)}"
    if not re.fullmatch(r"sha256:[0-9a-f]{64}", identity):
        raise ValueError("Expected a Docker image ID")
    existing = remote_id(ref)
    if existing is None:
        push(ref, identity)
    elif existing != identity:
        raise ValueError(f"Refusing to overwrite {ref}")
    # A retry for an older version must not roll back the default image.
    latest = subprocess.check_output(
        ["gh", "api", "repos/anfedoro/minsh/releases/latest", "--jq", ".tag_name"],
        text=True,
    ).strip()
    if tag == latest:
        push(f"{IMAGE}:latest", identity)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("tag")
    action = parser.add_mutually_exclusive_group(required=True)
    action.add_argument("--check", type=Path, metavar="ASSETS")
    action.add_argument("--load", type=Path, metavar="ASSETS")
    action.add_argument("--publish", metavar="IMAGE_ID")
    args = parser.parse_args()
    version = version_for(args.tag)
    if args.publish:
        publish(args.tag, args.publish)
        return
    commit = subprocess.check_output(
        ["git", "rev-parse", "--verify", f"refs/tags/{args.tag}^{{commit}}"], text=True
    ).strip()
    with tempfile.TemporaryDirectory() as tmp:
        image, identity = verified_image(
            args.check or args.load, version, commit, Path(tmp)
        )
        if args.load:
            subprocess.run(
                ["docker", "image", "load", "--input", image],
                check=True,
                stdout=sys.stderr,
            )
            subprocess.run(
                ["docker", "image", "inspect", identity],
                check=True,
                stdout=subprocess.DEVNULL,
            )
        print(f"image_id={identity}")


if __name__ == "__main__":
    main()
