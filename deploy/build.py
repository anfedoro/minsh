"""Build local distributions from an explicit, portable source snapshot."""

import gzip
import hashlib
import io
import json
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
if __package__:
    from .verify import tool_environment
else:
    # The isolated interpreter used by build.sh omits the script directory.
    sys.path.insert(0, str(ROOT / "deploy"))
    from verify import tool_environment

MANIFEST = "deploy/source-files.txt"
EXECUTABLES = {
    "deploy/minsh-admin",
    "deploy/build.sh",
    "deploy/install-linux.sh",
    "deploy/install-client.sh",
}


def source_archive(root, destination):
    paths = (root / MANIFEST).read_text(encoding="utf-8").splitlines()
    if paths != sorted(set(paths)) or MANIFEST not in paths:
        raise ValueError("Source manifest must be sorted, unique and include itself")
    with (
        destination.open("xb") as stream,
        gzip.GzipFile(filename="", mode="wb", fileobj=stream, mtime=0) as compressed,
        tarfile.open(fileobj=compressed, mode="w|") as archive,
    ):
        for name in paths:
            path = root / name
            if (
                not name
                or name.startswith("/")
                or set(name.split("/")) & {"", ".", ".."}
                or "\\" in name
                or not path.is_file()
                or path.resolve(strict=True) != path
            ):
                raise ValueError(f"Expected a regular source file: {name}")
            data = path.read_bytes()
            info = tarfile.TarInfo(name)
            info.mode = 0o755 if name in EXECUTABLES else 0o644
            info.size = len(data)
            archive.addfile(info, io.BytesIO(data))


def build_client(src, output, platform, version, digest):
    goos, arch = platform.split("/")
    subprocess.run(
        [
            "go",
            "build",
            "-mod=readonly",
            "-trimpath",
            "-buildvcs=false",
            "-ldflags",
            (
                f"-s -w -X minsh/client/internal/version.Release={version} "
                f"-X minsh/client/internal/version.SourceSHA256={digest}"
            ),
            "-o",
            output,
            "./cmd/minsh-client",
        ],
        cwd=src / "client",
        env=dict(tool_environment(), CGO_ENABLED="0", GOOS=goos, GOARCH=arch),
        check=True,
    )


def build(root, out, platforms):
    if not platforms or set(platforms) - {"linux/amd64", "darwin/arm64"}:
        raise ValueError("Unsupported or empty MINSH_PLATFORMS")
    version = tomllib.loads((root / "pyproject.toml").read_text())["project"]["version"]
    if not version or not all(c.isalnum() or c in ".-+" for c in version):
        raise ValueError("Invalid package version")
    out.mkdir(parents=True, exist_ok=True)
    if any(out.iterdir()):
        raise FileExistsError("Use a new or empty MINSH_DIST_DIR")
    with tempfile.TemporaryDirectory(prefix="minsh-build-") as tmp:
        src = Path(tmp) / "source"
        stage = Path(tmp) / "packages"
        stage.mkdir()
        archive = stage / f"minsh-{version}.tar.gz"
        source_archive(root, archive)
        with tarfile.open(archive) as snapshot:
            snapshot.extractall(src, filter="data")
        with archive.open("rb") as f:
            digest = hashlib.file_digest(f, "sha256").hexdigest()
        # Generate the marker after archiving to avoid hashing the hash itself.
        with (src / "src/minsh_server/source.sha256").open("x", encoding="ascii") as f:
            f.write(digest + "\n")
        metadata = {
            "version": version,
            "source": archive.name,
            "source_sha256": digest,
            "platforms": sorted(set(platforms)),
        }
        (stage / "release.json").write_text(
            json.dumps(metadata, indent=2) + "\n", encoding="ascii"
        )
        env = tool_environment()
        subprocess.run(
            ["uv", "build", "--wheel", "--out-dir", stage], cwd=src, env=env, check=True
        )
        shutil.copy(src / "deploy/install-client.sh", stage)
        for platform in sorted(set(platforms)):
            output = stage / ("minsh-" + platform.replace("/", "-"))
            build_client(src, output, platform, version, digest)
        records = []
        for path in sorted(stage.iterdir()):
            if path.name == ".gitignore":
                continue
            with path.open("rb") as source, (out / path.name).open("xb") as dest:
                shutil.copyfileobj(source, dest)
            target = out / path.name
            target.chmod(
                0o755
                if path.name.startswith(
                    ("minsh-linux-", "minsh-darwin-", "install-client.")
                )
                else 0o644
            )
            with target.open("rb") as f:
                records.append(
                    f"{hashlib.file_digest(f, 'sha256').hexdigest()}  {path.name}\n"
                )
        with (out / "SHA256SUMS").open("x", encoding="ascii") as f:
            f.writelines(records)


if __name__ == "__main__":
    version = tomllib.loads((ROOT / "pyproject.toml").read_text())["project"]["version"]
    build(
        ROOT,
        Path(os.getenv("MINSH_DIST_DIR") or ROOT / "dist" / f"minsh-{version}"),
        (os.getenv("MINSH_PLATFORMS") or "linux/amd64 darwin/arm64").split(),
    )
