"""Exercise the POSIX bootstrap without a network or a user profile."""

import hashlib
import os
from pathlib import Path
import subprocess

import pytest

ROOT = Path(__file__).resolve().parents[1]


@pytest.mark.parametrize(
    ("platform", "target"),
    [
        ("Linux-x86_64", "minsh-linux-amd64"),
        ("Linux-aarch64", "minsh-linux-arm64"),
        ("Darwin-x86_64", "minsh-darwin-amd64"),
        ("Darwin-arm64", "minsh-darwin-arm64"),
    ],
)
def test_stage_client(tmp_path, platform, target):
    home = tmp_path / "test home"
    dest = home / ".local/bin/next"
    script = (ROOT / "install").read_text()
    fixture = b"test binary"
    line = next(s for s in script.splitlines() if f"name={target};" in s)
    pin = line.split("pin=")[1].split()[0]
    assert len(bytes.fromhex(pin)) == 32
    for cmd, body in {
        "uname": 'case "$1" in -s) echo "${PLATFORM%-*}";; -m) echo "${PLATFORM#*-}";; esac',
        "curl": (
            'while [ "$1" != -o ]; do shift; done\n'
            'test "${3##*/}" = "$TARGET" || exit 1\n'
            'printf "test binary" > "$2"'
        ),
    }.items():
        tool = tmp_path / cmd
        tool.write_text("#!/bin/sh\n" + body + "\n")
        tool.chmod(0o700)

    def stage(text, system=platform):
        return subprocess.run(
            ["sh", "-c", text, "install", "--stage"],
            env=dict(HOME=str(home), PATH=f"{tmp_path}:{os.defpath}", TARGET=target, PLATFORM=system),
            capture_output=True,
            timeout=10,
        )

    assert stage(script, "Linux-i386").returncode
    assert b"checksum mismatch" in stage(script).stderr
    assert not list(dest.iterdir())
    test_script = script.replace(pin, hashlib.sha256(fixture).hexdigest())
    result = stage(test_script)
    assert result.returncode == 0, result.stderr
    assert (dest / "minsh").read_bytes() == fixture
    assert os.access(dest / "minsh", os.X_OK)
    assert stage(test_script).returncode
    assert (dest / "minsh").read_bytes() == fixture


def test_update_client(tmp_path):
    dest = tmp_path / "test bin"
    dest.mkdir()
    client = dest / "minsh"
    backup = dest / "minsh.previous"
    profile = tmp_path / "config.toml"
    profile.write_text("unchanged")
    script = (ROOT / "install").read_text()
    pin = next(s for s in script.splitlines() if "name=minsh-linux-amd64;" in s).split("pin=")[1].split()[0]
    new = tmp_path / "download"
    new.write_text('#!/bin/sh\n[ "$*" = "config validate" ] && [ -f "$HOME/config.toml" ]\n')
    verified = script.replace(pin, hashlib.sha256(new.read_bytes()).hexdigest())
    for name, body in {
        "uname": 'case "$1" in -s) echo Linux;; -m) echo x86_64;; esac',
        "curl": 'while [ "$1" != -o ]; do shift; done; cp "$HOME/download" "$2"',
    }.items():
        tool = tmp_path / name
        tool.write_text("#!/bin/sh\n" + body + "\n")
        tool.chmod(0o700)

    def update(text=verified):
        return subprocess.run(
            ["sh", "-c", text, "install", "--update"],
            env=dict(HOME=str(tmp_path), PATH=f"{tmp_path}:{os.defpath}", MINSH_BIN_DIR=str(dest)),
            capture_output=True,
            timeout=10,
        )

    assert update().returncode
    client.symlink_to(new)
    assert update().returncode
    client.unlink()
    for version in ("dev", "1.2.3", "0.2.0.dev0"):
        client.write_text(f"#!/bin/sh\necho minsh {version}\n")
        client.chmod(0o700)
        assert update().returncode
    old = b"#!/bin/sh\necho 'minsh 0.1.0 (source local)'\n"
    client.write_bytes(old)
    assert update(script).returncode
    profile.unlink()
    assert update().returncode
    assert client.read_bytes() == old and not backup.exists()
    profile.write_text("unchanged")
    backup.write_text("other")
    assert update().returncode and backup.read_text() == "other"
    backup.unlink()
    dest.chmod(0o775)
    result = update()
    assert b"writable by group or others" in result.stderr
    assert dest.stat().st_mode & 0o777 == 0o775
    assert result.returncode == 0, result.stderr
    assert client.read_bytes() == new.read_bytes()
    assert b"Already up to date" in update().stdout
    assert backup.read_bytes() == old and profile.read_text() == "unchanged"
    assert not list(dest.glob(".minsh.*"))
    backup.replace(client)
    assert client.read_bytes() == old
