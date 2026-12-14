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
