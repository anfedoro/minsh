"""Build standalone clients from an already signed MINSH release."""

import argparse
import tarfile
import tempfile
from pathlib import Path

from deploy.build import ROOT, build_client
from deploy.distribution import verify
from deploy.package_server import digest

TARGETS = ("linux", "darwin", "windows")


def build_clients(release, output, signers, version, commit):
    hashes = verify(release, signers, version, commit)
    source = f"minsh-{version}.tar.gz"
    if output.exists() or output.resolve().is_relative_to(release.resolve()):
        raise ValueError("Choose a new directory outside the signed release")
    with tempfile.TemporaryDirectory(dir=output.parent) as temp:
        src = Path(temp) / "source"
        stage = Path(temp) / "clients"
        stage.mkdir()
        with tarfile.open(release / source) as archive:
            archive.extractall(src, filter="data")
        installer = (ROOT / "install").read_bytes()
        (stage / "install").write_bytes(installer)
        records = {"install": digest(stage / "install")}
        for system in TARGETS:
            for arch in ("amd64", "arm64"):
                suffix = ".exe" if system == "windows" else ""
                name = f"minsh-{system}-{arch}{suffix}"
                binary = stage / name
                build_client(src, binary, f"{system}/{arch}", version, hashes[source])
                checksum = digest(binary)
                records[name] = checksum
                if name in hashes and hashes[name] != checksum:
                    raise ValueError(f"{name} differs from the original release")
        (stage / "SHA256SUMS").write_text(
            "".join(f"{records[name]}  {name}\n" for name in sorted(records)),
            encoding="ascii",
            newline="\n",
        )
        stage.rename(output)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("release", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument("--signers", type=Path, required=True)
    parser.add_argument("--version", required=True)
    parser.add_argument("--commit", required=True)
    build_clients(**vars(parser.parse_args()))
