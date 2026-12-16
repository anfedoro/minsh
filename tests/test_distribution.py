"""Exercise release signing with temporary keys and a synthetic Docker save."""

import hashlib
import io
import json
import os
import subprocess
import sys
import tarfile
import tempfile
from pathlib import Path

import pytest

from deploy import publish_server
from deploy.build import MANIFEST, source_archive
from deploy.distribution import SERVER, SUMS, assemble, check_commit, manifest, verify
from deploy.package_server import image_labels, prepare, write_bundle_files
from deploy.verify import native_platform
from tests.client_release import release_server


@pytest.mark.parametrize("algo", ["sha1", "sha256"])
def test_commit_matches_complete_archive(tmp_path, monkeypatch, algo):
    (tmp_path / "deploy").mkdir()
    (tmp_path / MANIFEST).write_text(f"deploy/build.sh\n{MANIFEST}\nexample\n")
    (tmp_path / "deploy/build.sh").write_text("#!/bin/sh\n")
    (tmp_path / "example").write_text("example")
    tree = b""
    for name in ("deploy/build.sh", MANIFEST, "example"):
        data = (tmp_path / name).read_bytes()
        oid = hashlib.new(algo, f"blob {len(data)}\0".encode() + data).hexdigest()
        mode = "100755" if name == "deploy/build.sh" else "100644"
        tree += f"{mode} blob {oid}\t{name}\0".encode()
    commit = "1" * len(oid)

    def git(args):
        assert args[:2] == ["git", "--no-replace-objects"] and args[-1] == commit
        return b"commit\n" if args[2] == "cat-file" else tree

    monkeypatch.setattr(subprocess, "check_output", git)
    source_archive(tmp_path, tmp_path / "one.tar.gz")
    check_commit(tmp_path / "one.tar.gz", commit)
    original = tree
    for tree, message in (
        (original + f"100644 blob {oid}\tlocal.txt\0".encode(), "file list"),
        (original.split(b"\0", 1)[1], "file list"),
        (original.replace(b"100755", b"100644"), "differs from commit"),
        (original.replace(b"100644", b"100755"), "differs from commit"),
        (original + f"120000 blob {oid}\tlink\0".encode(), "regular files"),
        (original + f"160000 commit {commit}\tnested\0".encode(), "regular files"),
    ):
        with pytest.raises(ValueError, match=message):
            check_commit(tmp_path / "one.tar.gz", commit)
    tree = original
    (tmp_path / "example").write_text("changed")
    source_archive(tmp_path, tmp_path / "two.tar.gz")
    with pytest.raises(ValueError, match="differs from commit"):
        check_commit(tmp_path / "two.tar.gz", commit)


@pytest.fixture
def package(tmp_path):
    if not os.getenv("MINSH_TEST_RELEASE"):
        pytest.skip("requires a packaged release")
    release = Path(os.environ["MINSH_TEST_RELEASE"])
    tag, meta, wheel_sha, templates = prepare(release, tmp_path / "context")
    bundle = tmp_path / "bundle"
    bundle.mkdir()
    raw = json.dumps(
        {
            "architecture": "amd64",
            "os": "linux",
            "config": {"User": "10001:10001", "Labels": image_labels(meta, wheel_sha)},
        }
    ).encode()
    record = json.dumps([{"RepoTags": [tag], "Config": "config.json"}]).encode()
    with tarfile.open(bundle / "minsh-server.tar", "w") as archive:
        for name, data in [("manifest.json", record), ("config.json", raw)]:
            entry = tarfile.TarInfo(name)
            entry.size = len(data)
            archive.addfile(entry, io.BytesIO(data))
    write_bundle_files(
        bundle,
        tag,
        meta,
        wheel_sha,
        templates,
        "sha256:" + hashlib.sha256(raw).hexdigest(),
    )
    server = tmp_path / SERVER

    def pack():
        with tarfile.open(server, "w:gz") as archive:
            for path in sorted(bundle.iterdir()):
                archive.add(path, arcname=path.name)

    pack()
    return release, server, meta["version"], pack


def sign(directory, domain, signers):
    with tempfile.TemporaryDirectory() as tmp:
        key = Path(tmp) / "key"
        subprocess.run(
            ["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "fixture", "-f", key],
            check=True,
        )
        signers.write_text("minsh " + key.with_suffix(".pub").read_text())
        subprocess.run(
            [
                "ssh-keygen",
                "-q",
                "-Y",
                "sign",
                "-n",
                domain,
                "-f",
                key,
                directory / SUMS,
            ],
            check=True,
        )


def test_refuse_mixed_server_files(tmp_path, package):
    release, server, _, pack = package
    (tmp_path / "bundle" / "load-server.sh").write_text("changed")
    pack()
    out = tmp_path / "dist"
    with pytest.raises(ValueError, match="Server package mismatch"):
        assemble(release, server, out, None)
    assert not out.exists()


def test_release_revision(tmp_path, package, monkeypatch):
    release, server, version, _ = package
    revision = "a" * 40
    checked = []
    monkeypatch.setattr(
        "deploy.distribution.check_commit", lambda path, commit: checked.append(commit)
    )
    out = tmp_path / "dist"
    domain = assemble(release, server, out, revision)
    assert checked == [revision]
    assert domain == "minsh-release-" + version
    signers = tmp_path / "trusted"
    sign(out, domain, signers)
    verify(out, signers, version, revision)
    with pytest.raises(ValueError, match="Unexpected revision"):
        verify(out, signers, version, "b" * 40)
    with pytest.raises(subprocess.CalledProcessError):
        verify(out, signers, version, None)


def test_verified_image_uses_signed_archive(tmp_path, package, monkeypatch):
    release, server, version, _ = package
    commit = "1" * 40
    out = tmp_path / "dist"
    signers = tmp_path / "trusted"
    checked = []

    def check(source, revision):
        assert source.read_bytes() == (release / f"minsh-{version}.tar.gz").read_bytes()
        checked.append(revision)

    monkeypatch.setattr("deploy.distribution.check_commit", check)
    monkeypatch.setattr(publish_server, "check_commit", check)
    monkeypatch.setattr(publish_server, "SIGNERS", signers)
    domain = assemble(release, server, out, commit)
    sign(out, domain, signers)
    image, identity = publish_server.verified_image(
        out, version, commit, tmp_path / "ok"
    )
    assert checked == [commit, commit]
    assert (
        identity
        == json.loads((tmp_path / "bundle/server.json").read_bytes())["image_id"]
    )
    assert image.read_bytes() == (tmp_path / "bundle/minsh-server.tar").read_bytes()
    with pytest.raises(ValueError, match="revision"):
        publish_server.verified_image(out, version, "2" * 40, tmp_path / "wrong")
    (out / SERVER).write_bytes(b"modified")
    with pytest.raises(ValueError, match="signed manifest"):
        publish_server.verified_image(out, version, commit, tmp_path / "tampered")


@pytest.mark.parametrize("tag", ["client-v1.2.3", "v1.2.3-rc1", "v1.2", "main", ""])
def test_publication_requires_server_version(tag):
    with pytest.raises(ValueError, match="stable"):
        publish_server.version_for(tag)


def test_registry_publication(monkeypatch):
    identity = "sha256:" + "1" * 64
    version = publish_server.IMAGE + ":1.2.3"
    latest = publish_server.IMAGE + ":latest"
    registry = {}
    pushed = []

    def docker(cmd, **kwargs):
        ref = cmd[-1]
        if cmd[1:5] == ["buildx", "imagetools", "inspect", "--raw"]:
            if ref not in registry:
                return subprocess.CompletedProcess(
                    cmd, 1, stderr=f"ERROR: {ref}: not found\n"
                )
            data = json.dumps({"config": {"digest": registry[ref]}})
            return subprocess.CompletedProcess(cmd, 0, stdout=data)
        if cmd[1:3] == ["image", "tag"]:
            assert cmd[3] == identity
        else:
            assert cmd[1:3] == ["image", "push"]
            registry[ref] = identity
            pushed.append(ref)

    monkeypatch.setattr(subprocess, "run", docker)
    monkeypatch.setattr(subprocess, "check_output", lambda *a, **kw: "v1.2.3\n")
    publish_server.publish("v1.2.3", identity)
    assert pushed == [version, latest]
    monkeypatch.setattr(subprocess, "check_output", lambda *a, **kw: "v1.2.4\n")
    publish_server.publish("v1.2.3", identity)
    assert pushed == [version, latest]
    with pytest.raises(ValueError, match="overwrite"):
        publish_server.publish("v1.2.3", "sha256:" + "2" * 64)
    assert pushed == [version, latest]


def test_registry_error_is_not_an_absent_tag(monkeypatch):
    def denied(cmd, **kwargs):
        assert cmd[1] == "buildx"
        return subprocess.CompletedProcess(cmd, 1, stderr="unauthorized")

    monkeypatch.setattr(subprocess, "run", denied)
    with pytest.raises(RuntimeError, match="unauthorized"):
        publish_server.publish("v1.2.3", "sha256:" + "1" * 64)


def test_signed_snapshot(tmp_path, package):
    release, server, version, _ = package
    out = tmp_path / "dist"
    domain = assemble(release, server, out, None)
    assert domain == "minsh-snapshot-" + version
    with pytest.raises(ValueError, match="new distribution"):
        assemble(release, server, out, None)
    signers = tmp_path / "trusted"
    sign(out, domain, signers)
    verify(out, signers, version, None)
    with pytest.raises(subprocess.CalledProcessError):
        verify(out, signers, version, "1" * 40)
    with pytest.raises(subprocess.CalledProcessError):
        verify(out, signers, version + ".1", None)
    with pytest.raises(ValueError, match="independently trusted"):
        verify(out, out / "REVISION", version, None)
    other = tmp_path / "different_signer"
    other.write_text(signers.read_text().replace("minsh ", "other "))
    with pytest.raises(subprocess.CalledProcessError):
        verify(out, other, version, None)
    other_key = tmp_path / "other_key"
    fixture = tmp_path / "other"
    fixture.mkdir()
    (fixture / SUMS).write_bytes((out / SUMS).read_bytes())
    sign(fixture, domain, other_key)
    with pytest.raises(subprocess.CalledProcessError):
        verify(out, other_key, version, None)
    with release_server(out, tmp_path) as (url, pem):
        cmd = subprocess.check_output(
            [
                sys.executable,
                "-B",
                "-m",
                "deploy.distribution",
                "verify",
                out,
                "--version",
                version,
                "--snapshot",
                "--signers",
                signers,
                "--client-url",
                url,
                "--stage",
            ],
            text=True,
        )
        dest = tmp_path / "staged"
        subprocess.run(
            ["sh", "-c", cmd],
            cwd=tmp_path,
            env={
                "HOME": str(tmp_path),
                "PATH": "/usr/bin:/bin",
                "CURL_CA_BUNDLE": str(pem),
                "MINSH_BIN_DIR": str(dest),
            },
            check=True,
            timeout=20,
        )
        native = release / f"minsh-{native_platform()}"
        assert (dest / "minsh").read_bytes() == native.read_bytes()

    for name in (SERVER, "install-client.sh", "SHA256SUMS", "REVISION"):
        path = out / name
        original = path.read_bytes()
        path.write_bytes(b"changed")
        with pytest.raises(ValueError, match="contents differ"):
            verify(out, signers, version, None)
        path.write_bytes(original)
    (out / SERVER).unlink()
    (out / SUMS).write_bytes(manifest(out))
    with pytest.raises(subprocess.CalledProcessError):
        verify(out, signers, version, None)
