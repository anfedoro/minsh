"""Source archives are portable snapshots, not copies of a checkout."""

import hashlib
import json
import os
import platform
import subprocess
import sys
import tarfile
import tomllib
import zipfile
from email.parser import BytesHeaderParser
from pathlib import Path

import pytest

from deploy.build import MANIFEST, ROOT, build, source_archive
from deploy.verify import client_command, inspect_release, native_platform, tool_environment
from tests.client_release import release_server


def test_tool_environment(monkeypatch, tmp_path):
    for name in (
        "UNRELATED_SETTING", "EXAMPLE_API_KEY", "PYTEST_ADDOPTS", "PYTHONPATH",
        "MINSH_TEST_BINARY", "MINSH_TEST_IMAGE", "GOFLAGS", "UV_INDEX_URL",
        "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS",
    ):
        monkeypatch.setenv(name, "unrelated-setting-marker")
    monkeypatch.setenv("GOPROXY", "off")
    monkeypatch.setenv("GOWORK", "auto")
    monkeypatch.setenv("UV_OFFLINE", "1")
    monkeypatch.setenv("GOMODCACHE", str(tmp_path))
    env = tool_environment()
    assert "unrelated-setting-marker" not in env.values()
    assert env["GOWORK"] == env["GOPROXY"] == "off"
    assert env["GOMODCACHE"] == str(tmp_path)
    assert env["UV_OFFLINE"] == "1"
    assert env["PATH"] == os.environ["PATH"]


def test_server_version_has_clean_output(tmp_path):
    result = subprocess.run(
        [sys.executable, "-IB", "-m", "minsh_server", "--version"],
        cwd=tmp_path,
        env={"HOME": str(tmp_path), "PATH": os.defpath},
        capture_output=True,
        text=True,
        check=True,
        timeout=20,
    )
    assert result.stdout.startswith("minsh-server ")
    assert result.stderr == ""


@pytest.mark.parametrize(
    "url",
    [
        "http://example.test",
        "https://a:b@example.test",
        "https://x/..",
        "https://x?a=b",
        "https://x/\n",
    ],
)
def test_client_command_refuses_invalid_url(tmp_path, url):
    with pytest.raises(ValueError, match="HTTPS"):
        client_command(tmp_path, url)


def test_setup_unsupported_platform(tmp_path):
    uname = tmp_path / "uname"
    uname.write_text("#!/bin/sh\necho unsupported\n")
    uname.chmod(0o700)
    result = subprocess.run(
        ["sh", ROOT / "deploy/install-client.sh", "--setup"],
        check=False,
        env={"PATH": f"{tmp_path}:/usr/bin:/bin", "HOME": str(tmp_path)},
        capture_output=True,
        timeout=10,
    )
    assert result.returncode and b"platform" in result.stderr
    assert not (tmp_path / ".local").exists()


@pytest.mark.skipif(
    not os.getenv("MINSH_TEST_RELEASE"), reason="requires packaged release"
)
def test_verified_download_and_rollback(tmp_path):
    release = Path(os.environ["MINSH_TEST_RELEASE"])
    native = release / f"minsh-{native_platform()}"
    home = tmp_path / "user home"
    stage = home / "bin" / "next"
    stage.mkdir(parents=True)
    installed = home / "bin" / "minsh"
    installed.write_bytes(b"old client")
    cfg = home / (
        "Library/Application Support/minsh"
        if platform.system() == "Darwin"
        else ".config/minsh"
    )
    cfg.mkdir(parents=True)
    (cfg / "config.toml").write_text("private profile")
    scratch = tmp_path / "temporary files"
    scratch.mkdir()
    env = {
        "PATH": "/usr/bin:/bin",
        "HOME": str(home),
        "MINSH_BIN_DIR": str(stage),
        "TMPDIR": str(scratch),
        "NO_PROXY": "localhost,127.0.0.1",
    }
    for corrupt in ["install-client.sh", "SHA256SUMS", native.name, None]:
        with release_server(release, tmp_path, corrupt=corrupt) as (url, pem):
            cmd = client_command(release, url, stage=True)
            result = subprocess.run(
                ["sh", "-c", cmd],
                check=False,
                env=dict(env, CURL_CA_BUNDLE=str(pem)),
                capture_output=True,
                timeout=15,
                cwd=home,
            )
            if corrupt:
                assert result.returncode and b"checksum" in result.stderr, result.stderr
                assert not list(stage.iterdir())
            else:
                assert result.returncode == 0, result.stderr
                assert (stage / "minsh").read_bytes() == native.read_bytes()
            assert not list(scratch.iterdir())
            assert installed.read_bytes() == b"old client"
    backup = installed.with_name("minsh.previous")
    backup.hardlink_to(installed)
    (stage / "minsh").replace(installed)
    assert subprocess.check_output(
        [installed, "--version"], env=env
    ) == subprocess.check_output([native, "--version"], env=env)
    backup.replace(installed)
    assert installed.read_bytes() == b"old client"
    assert (cfg / "config.toml").read_text() == "private profile"


def test_release_integrity(tmp_path):
    source = tmp_path / "minsh-0.1.0.tar.gz"
    source.write_bytes(b"fixture")
    digest = hashlib.sha256(source.read_bytes()).hexdigest()
    (tmp_path / "release.json").write_text(
        json.dumps(
            {
                "version": "0.1.0",
                "source": source.name,
                "source_sha256": digest,
                "platforms": ["linux/amd64"],
            }
        )
    )
    client = tmp_path / "minsh-linux-amd64"
    client.write_bytes(b"client")
    (tmp_path / "install-client.sh").write_bytes(b"installer")
    wheel = tmp_path / "minsh_server-0.1.0-py3-none-any.whl"
    sums = tmp_path / "SHA256SUMS"

    def package(marker):
        with zipfile.ZipFile(wheel, "w") as archive:
            archive.writestr("minsh_server/source.sha256", marker + "\n")
        sums.write_text(
            "".join(
                f"{hashlib.sha256(p.read_bytes()).hexdigest()}  {p.name}\n"
                for p in sorted(tmp_path.iterdir())
                if p != sums
            )
        )

    package("0" * 64)
    with pytest.raises(ValueError, match="Wheel source"):
        inspect_release(tmp_path)
    package(digest)
    assert inspect_release(tmp_path)[1] == wheel
    valid = sums.read_bytes()
    sums.write_bytes(valid + valid)
    with pytest.raises(ValueError, match="checksum"):
        inspect_release(tmp_path)
    sums.write_bytes(valid)
    client.write_bytes(b"changed")
    with pytest.raises(ValueError, match="checksum"):
        inspect_release(tmp_path)
    client.unlink()
    client.symlink_to(source)
    with pytest.raises(ValueError, match="regular files"):
        inspect_release(tmp_path)


def test_license_and_client_notices():
    project = tomllib.loads((ROOT / "pyproject.toml").read_text())["project"]
    assert project["license"] == "Apache-2.0"
    assert project["authors"] == [{"name": "MINSH contributors"}]
    license_text = (ROOT / "LICENSE").read_bytes()
    assert hashlib.sha256(license_text).hexdigest() == (
        "cfc7749b96f63bd31c3c42b5c471bf756814053e847c10f3eb003417bc523d30"
    )
    notice = (ROOT / "NOTICE").read_bytes()
    assert b"Copyright 2026 MINSH contributors" in notice
    data = (ROOT / "client/cmd/minsh-client/licenses.txt").read_bytes()
    assert data.startswith(notice + b"\n" + license_text)
    assert b"pdfium-binaries / licenses/pdfium.txt" in data
    for requirement in (ROOT / "client/go.mod").read_text().splitlines():
        if requirement.startswith("\t"):
            name, version, *_ = requirement.split()
            assert f"--- {name}@{version} / ".encode() in data


@pytest.mark.skipif(not os.getenv("MINSH_TEST_RELEASE"), reason="requires packages")
def test_packaged_licenses():
    release = Path(os.environ["MINSH_TEST_RELEASE"])
    _, wheel = inspect_release(release)
    with zipfile.ZipFile(wheel) as z:
        (info,) = [name for name in z.namelist() if name.endswith(".dist-info/METADATA")]
        headers = BytesHeaderParser().parsebytes(z.read(info))
        assert headers["License-Expression"] == "Apache-2.0"
        assert headers["Author"] == "MINSH contributors"
        assert set(headers.get_all("License-File")) == {"LICENSE", "NOTICE"}
        for name in ("LICENSE", "NOTICE"):
            path = info.removesuffix("METADATA") + "licenses/" + name
            assert z.read(path) == (ROOT / name).read_bytes()
    client = release / f"minsh-{native_platform()}"
    notices = (ROOT / "client/cmd/minsh-client/licenses.txt").read_bytes()
    assert subprocess.check_output([client, "--licenses"]) == notices


def test_public_pdf_fixture():
    # Two synthetic pages: a text continuation case and a one-pixel red scan.
    # Review any change to the binary fixture before updating this digest.
    pdf = ROOT / "client/stdio/tests/integration/testdata/text-and-scan.pdf"
    assert hashlib.sha256(pdf.read_bytes()).hexdigest() == (
        "ecb2ce19fa0cbfa26764f6aa1224f04ed62ef8a46522c341a426917fa3f5bf5d"
    )


def test_source_contents_and_identity(tmp_path):
    output = tmp_path / "source.tar.gz"
    source_archive(ROOT, output)
    paths = (ROOT / MANIFEST).read_text().splitlines()
    assert {
        ".github/workflows/check.yml",
        "LICENSE",
        "NOTICE",
        "client/cmd/minsh-client/licenses.txt",
        "README.md",
        "CHANGELOG.md",
        "SECURITY.md",
    }.issubset(paths)
    with tarfile.open(output) as archive:
        assert archive.getnames() == paths
        for member in archive:
            assert member.isfile()
            assert member.uid == member.gid == member.mtime == 0
            assert not member.uname and not member.gname
            assert member.name != ".env" and ".codebase-memory" not in member.name
            assert (
                archive.extractfile(member).read() == (ROOT / member.name).read_bytes()
            )
        assert archive.getmember("deploy/build.sh").mode == 0o755
    for folder in ("client", "src/minsh_server", "deploy", "tests"):
        for p in (ROOT / folder).rglob("*"):
            if p.is_file() and p.suffix in {
                ".go",
                ".py",
                ".sh",
                ".html",
                ".js",
                ".css",
            }:
                assert p.relative_to(ROOT).as_posix() in paths


def test_snapshot_excludes_extra_files_and_refuses_symlinks(tmp_path):
    root = tmp_path / "source"
    (root / "deploy").mkdir(parents=True)
    (root / MANIFEST).write_text(f"{MANIFEST}\nexample\n")
    (root / "example").write_text("ok")
    (root / "deploy/private.env").write_text("fixture")
    a, b = tmp_path / "a.tar.gz", tmp_path / "b.tar.gz"
    source_archive(root, a)
    os.utime(root / "example", (1000, 1000))
    source_archive(root, b)
    assert a.read_bytes() == b.read_bytes()
    with tarfile.open(a) as archive:
        assert archive.getnames() == [MANIFEST, "example"]
    (root / "example").unlink()
    (root / "example").symlink_to(root / "deploy/private.env")
    with pytest.raises(ValueError):
        source_archive(root, tmp_path / "denied.tar.gz")


def test_build_preserves_existing_directory(tmp_path):
    previous = tmp_path / "minsh-linux-amd64"
    previous.write_text("previous")
    with pytest.raises(FileExistsError):
        build(ROOT, tmp_path, ["linux/amd64"])
    assert previous.read_text() == "previous"
