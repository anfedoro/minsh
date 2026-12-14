"""Build standalone clients from a signed MINSH release or a checked source archive."""

import argparse
import re
import tarfile
import tempfile
from pathlib import Path

from deploy.build import ROOT, build_client
from deploy.distribution import check_commit, verify
from deploy.package_server import digest

TARGETS = ("linux", "darwin", "windows")


def build_clients(release, output, signers, version, commit):
    if not re.fullmatch(r"[0-9]+[.][0-9]+[.][0-9]+", version):
        raise ValueError("Expected a numeric client release version")
    if release.is_file():
        if signers:
            raise ValueError("Use --signers only with signed release directories")
        source = release
        check_commit(source, commit)
        hashes = {}
    else:
        if not signers:
            raise ValueError("Signed release directories require --signers")
        hashes = verify(release, signers, version, commit)
        source = release / f"minsh-{version}.tar.gz"
    source_hash = digest(source)
    if output.exists() or output.resolve().is_relative_to(release.resolve()):
        raise ValueError("Choose a new directory outside the signed release")
    with tempfile.TemporaryDirectory(dir=output.parent) as temp:
        src = Path(temp) / "source"
        stage = Path(temp) / "clients"
        stage.mkdir()
        with tarfile.open(source) as archive:
            archive.extractall(src, filter="data")
        installer = (ROOT / "install").read_text(encoding="ascii")
        installer = re.sub(r"/client-v[0-9.]+", f"/client-v{version}", installer)
        records = {}
        for system in TARGETS:
            for arch in ("amd64", "arm64"):
                suffix = ".exe" if system == "windows" else ""
                name = f"minsh-{system}-{arch}{suffix}"
                binary = stage / name
                build_client(src, binary, f"{system}/{arch}", version, source_hash)
                checksum = digest(binary)
                records[name] = checksum
                if name in hashes and hashes[name] != checksum:
                    raise ValueError(f"{name} differs from the original release")
                pattern = rf"({re.escape(name)}['; ].*?pin\s*=\s*'?)[0-9a-f]{{64}}"
                installer, count = re.subn(pattern, rf"\g<1>{checksum}", installer)
                if count != 1:
                    raise ValueError(f"Expected one installer pin for {name}")
        (stage / "install").write_text(installer, encoding="ascii", newline="\n")
        records["install"] = digest(stage / "install")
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
    parser.add_argument("--signers", type=Path)
    parser.add_argument("--version", required=True)
    parser.add_argument("--commit", required=True)
    build_clients(**vars(parser.parse_args()))
