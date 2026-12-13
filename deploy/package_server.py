"""Package a trusted MINSH release for offline installation on Linux amd64."""

import argparse
import hashlib
import json
import re
import shutil
import subprocess
import tarfile
import tempfile
from pathlib import Path

from deploy.verify import inspect_release

CONTEXT = (
    "Dockerfile",
    "pyproject.toml",
    "uv.lock",
    "README.md",
    "LICENSE",
    "NOTICE",
    "deploy/check-upgrade.py",
)
TEMPLATES = {
    "LICENSE": "LICENSE",
    "NOTICE": "NOTICE",
    "compose.yaml": "deploy/compose.release.yaml",
    "load-server.sh": "deploy/load-server.sh",
}


def digest(path):
    with path.open("rb") as f:
        return hashlib.file_digest(f, "sha256").hexdigest()


def prepare(release, context):
    meta, wheel = inspect_release(release)
    tag = f"minsh-server:{meta['version']}-{meta['source_sha256'][:16]}"
    if not re.fullmatch(r"minsh-server:[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}", tag):
        raise ValueError("Invalid image tag")
    with tarfile.open(release / meta["source"]) as src:
        files = {}
        for name in (*CONTEXT, *TEMPLATES.values()):
            member = src.getmember(name)
            if not member.isfile():
                raise ValueError(f"Expected regular file {name}")
            files[name] = src.extractfile(member).read()
    for name in CONTEXT:
        target = context / name
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(files[name])
    shutil.copyfile(wheel, context / wheel.name)
    templates = {k: files[v].decode() for k, v in TEMPLATES.items()}
    return tag, meta, digest(wheel), templates


def image_id(path, tag, labels):
    with tarfile.open(path) as archive:
        manifest = json.load(archive.extractfile("manifest.json"))
        if len(manifest) != 1 or manifest[0]["RepoTags"] != [tag]:
            raise ValueError("Unexpected image manifest")
        raw = archive.extractfile(manifest[0]["Config"]).read()
        config = json.loads(raw)
    if config["config"].get("User") != "10001:10001":
        raise ValueError("Expected MINSH image user 10001:10001")
    if (config["os"], config["architecture"]) != (
        "linux",
        "amd64",
    ) or not labels.items() <= config["config"]["Labels"].items():
        raise ValueError("Image metadata mismatch")
    return "sha256:" + hashlib.sha256(raw).hexdigest()


def image_labels(meta, wheel_sha):
    return {
        "org.opencontainers.image.version": meta["version"],
        "io.minsh.source.sha256": meta["source_sha256"],
        "io.minsh.wheel.sha256": wheel_sha,
    }


def write_bundle_files(bundle, tag, meta, wheel_sha, templates, identity):
    """Render the companion files next to the saved image."""
    for name, template in templates.items():
        (bundle / name).write_text(
            template.replace("@IMAGE@", tag).replace("@IMAGE_ID@", identity)
        )
    (bundle / "server.json").write_text(
        json.dumps(
            {
                "version": meta["version"],
                "source_sha256": meta["source_sha256"],
                "wheel_sha256": wheel_sha,
                "platform": "linux/amd64",
                "image": tag,
                "image_id": identity,
            },
            indent=2,
        )
        + "\n"
    )
    (bundle / "server.env.example").write_text(
        "COMPOSE_PROJECT_NAME=minsh-personal\nMINSH_PUBLIC_BASE_URL=http://localhost:3600\n"
        "MINSH_BIND_ADDRESS=127.0.0.1\nMINSH_PORT=3600\n"
    )
    records = [f"{digest(p)}  {p.name}\n" for p in sorted(bundle.iterdir())]
    (bundle / "SHA256SUMS").write_text("".join(records))


def package(release, output):
    if output.exists() or output.is_symlink() or not output.name.endswith(".tar.gz"):
        raise ValueError("Specify a new .tar.gz output outside the verified release")
    if output.resolve().is_relative_to(release.resolve()):
        raise ValueError("Preserve the verified release directory")
    with tempfile.TemporaryDirectory(prefix="minsh-server-") as tmp:
        context = Path(tmp) / "build"
        bundle = Path(tmp) / "bundle"
        bundle.mkdir()
        image = bundle / "minsh-server.tar"
        tag, meta, wheel_sha, templates = prepare(release, context)
        labels = image_labels(meta, wheel_sha)
        current = subprocess.check_output(
            [
                "docker",
                "image",
                "ls",
                "--no-trunc",
                "--quiet",
                "--filter",
                f"reference={tag}",
            ],
            text=True,
        ).strip()
        if current:
            raise FileExistsError(f"Image already exists: {tag} {current}")
        print(f"Building release image {tag}", flush=True)
        subprocess.run(
            [
                "docker",
                "buildx",
                "build",
                "--target",
                "release",
                "--platform",
                "linux/amd64",
                "--provenance=false",
                "--load",
                "--tag",
                tag,
                *(f"--label={key}={value}" for key, value in labels.items()),
                ".",
            ],
            cwd=context,
            check=True,
        )
        loaded = subprocess.check_output(
            ["docker", "image", "inspect", "--format", "{{.Id}}", tag], text=True
        ).strip()
        print(f"Retaining release image {tag} {loaded}", flush=True)
        subprocess.run(["docker", "image", "save", "--output", image, tag], check=True)
        identity = image_id(image, tag, labels)
        if loaded != identity:
            raise ValueError("Saved image differs from the built image")
        write_bundle_files(bundle, tag, meta, wheel_sha, templates, identity)
        with tempfile.NamedTemporaryFile(dir=output.parent) as temp:
            with tarfile.open(fileobj=temp, mode="w|gz", compresslevel=1) as archive:
                for p in sorted(bundle.iterdir()):
                    entry = tarfile.TarInfo(p.name)
                    entry.mode = 0o755 if p.name == "load-server.sh" else 0o644
                    entry.size = p.stat().st_size
                    with p.open("rb") as f:
                        archive.addfile(entry, f)
            temp.flush()
            output.hardlink_to(temp.name)
    print(tag, identity)
    print(f"{digest(output)}  {output.name}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("release", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    package(args.release, args.output)
