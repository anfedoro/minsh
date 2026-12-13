"""Tests for the detached MINSH server lifecycle."""

from pathlib import Path
import sys
import time
from types import SimpleNamespace
from unittest.mock import patch

import pytest

from minsh_server.lifecycle import DaemonError, DaemonStatus, get_paths, inspect, start_detached, stop
from minsh_server.main import main


def _child_command(*, seconds: float = 30.0, exit_code: int | None = None) -> list[str]:
    ending = f"raise SystemExit({exit_code})" if exit_code is not None else f"time.sleep({seconds})"
    return [
        sys.executable,
        "-c",
        f"import sys,time; print('stdout-line', flush=True); print('stderr-line', file=sys.stderr, flush=True); {ending}",
    ]


def test_foreground_start_remains_attached() -> None:
    settings = SimpleNamespace(host="127.0.0.1", port=8765)
    app = object()
    with (
        patch("minsh_server.main.load_environment"),
        patch("minsh_server.main.Settings.from_env", return_value=settings),
        patch("minsh_server.main.configure_logging"),
        patch("minsh_server.main.create_app", return_value=app),
        patch("uvicorn.run") as run,
    ):
        assert main(["start"]) == 0

    run.assert_called_once_with(
        app,
        host="127.0.0.1",
        port=8765,
        log_config=None,
        access_log=False,
        proxy_headers=False,
        ws_max_size=(8 << 20) + 65536,
    )


def test_detached_cli_starts_with_pid_and_log_paths(tmp_path: Path, capsys: pytest.CaptureFixture[str]) -> None:
    paths = get_paths(tmp_path)
    with patch("minsh_server.main.get_paths", return_value=paths) as get_paths_mock:
        with patch("minsh_server.main.start_detached", return_value=12345) as start:
            assert main(["start", "-d"]) == 0

    start.assert_called_once_with([sys.executable, "-m", "minsh_server"], paths)
    get_paths_mock.assert_called()
    output = capsys.readouterr().out
    assert "MINSH started in detached mode" in output
    assert "PID: 12345" in output
    assert str(paths.log_file) in output


def test_detached_log_pid_and_stop(tmp_path: Path) -> None:
    paths = get_paths(tmp_path)
    pid = start_detached(_child_command(), paths)
    try:
        assert paths.pid_file.read_text(encoding="ascii").strip() == str(pid)
        for _ in range(20):
            if "stderr-line" in paths.log_file.read_text(encoding="utf-8"):
                break
            time.sleep(0.05)
        log = paths.log_file.read_text(encoding="utf-8")
        assert "stdout-line" in log
        assert "stderr-line" in log
        assert inspect(paths) == DaemonStatus(pid=pid, running=True, stale=False)
        result = stop(paths)
        assert result.pid == pid
        assert result.running is False
        assert not paths.pid_file.exists()
    finally:
        if paths.pid_file.exists():
            try:
                stop(paths)
            except DaemonError:
                pass


def test_stale_pid_is_replaced(tmp_path: Path) -> None:
    paths = get_paths(tmp_path)
    paths.state_dir.mkdir(mode=0o700, exist_ok=True)
    paths.pid_file.write_text("2147483647\n", encoding="ascii")
    pid = start_detached(_child_command(), paths)
    try:
        assert int(paths.pid_file.read_text(encoding="ascii")) == pid
    finally:
        stop(paths)


def test_duplicate_detached_start_is_prevented(tmp_path: Path) -> None:
    paths = get_paths(tmp_path)
    pid = start_detached(_child_command(), paths)
    try:
        with pytest.raises(DaemonError, match="already running"):
            start_detached(_child_command(), paths)
    finally:
        stop(paths)


def test_failed_detached_start_reports_log_and_removes_pid(tmp_path: Path) -> None:
    paths = get_paths(tmp_path)
    with pytest.raises(DaemonError, match="stderr-line"):
        start_detached(_child_command(exit_code=7), paths)
    assert not paths.pid_file.exists()
