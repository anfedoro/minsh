"""Detached process lifecycle helpers for the MINSH server."""

from dataclasses import dataclass
import errno
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import time
from typing import Sequence


class DaemonError(RuntimeError):
    """Raised when a detached process cannot be started or managed safely."""


@dataclass(frozen=True, slots=True)
class DaemonPaths:
    """Persistent state paths for one detached MINSH process."""

    state_dir: Path

    @property
    def pid_file(self) -> Path:
        return self.state_dir / "server.pid"

    @property
    def log_file(self) -> Path:
        return self.state_dir / "server.stderr.log"

    @property
    def lock_file(self) -> Path:
        return self.state_dir / "server.pid.starting"


@dataclass(frozen=True, slots=True)
class DaemonStatus:
    """Current state of a detached process PID record."""

    pid: int | None
    running: bool
    stale: bool


def get_paths(state_dir: Path | None = None) -> DaemonPaths:
    """Return the server's persistent detached state paths."""
    selected = state_dir or Path.home() / ".local" / "state" / "minsh-server"
    return DaemonPaths(selected)


def inspect(paths: DaemonPaths) -> DaemonStatus:
    """Inspect the PID file without changing it."""
    if paths.lock_file.exists():
        raise DaemonError(f"Detached start is already in progress: {paths.lock_file}")
    return _inspect_pid(paths)


def _inspect_pid(paths: DaemonPaths) -> DaemonStatus:
    """Inspect a PID file while the caller owns the startup lock."""
    if not paths.pid_file.exists():
        return DaemonStatus(pid=None, running=False, stale=False)
    try:
        pid = int(paths.pid_file.read_text(encoding="ascii").strip())
    except (OSError, UnicodeError, ValueError) as exc:
        raise DaemonError(f"Cannot read PID file: {paths.pid_file}") from exc
    if pid <= 0:
        return DaemonStatus(pid=None, running=False, stale=True)
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return DaemonStatus(pid=pid, running=False, stale=True)
    except PermissionError as exc:
        raise DaemonError(f"Permission denied while checking PID {pid}") from exc
    except OSError as exc:
        if exc.errno == errno.ESRCH:
            return DaemonStatus(pid=pid, running=False, stale=True)
        if exc.errno == errno.EPERM:
            raise DaemonError(f"Permission denied while checking PID {pid}") from exc
        raise DaemonError(f"Cannot check PID {pid}: {exc}") from exc
    if _is_zombie(pid):
        return DaemonStatus(pid=pid, running=False, stale=True)
    return DaemonStatus(pid=pid, running=True, stale=False)


def start_detached(
    command: Sequence[str],
    paths: DaemonPaths,
    *,
    env: dict[str, str] | None = None,
    cwd: str | Path | None = None,
) -> int:
    """Start one detached child with stdout and stderr merged into its stderr log."""
    try:
        paths.state_dir.mkdir(mode=0o700, parents=True, exist_ok=True)
    except OSError as exc:
        raise DaemonError(f"Cannot create detached state directory: {paths.state_dir}") from exc
    try:
        lock_fd = os.open(paths.lock_file, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
    except FileExistsError as exc:
        raise DaemonError(f"Detached start is already in progress: {paths.lock_file}") from exc
    except OSError as exc:
        raise DaemonError(f"Cannot create detached state directory: {paths.state_dir}") from exc

    try:
        existing = _inspect_pid(paths)
        if existing.running:
            raise DaemonError(f"MINSH is already running with PID {existing.pid}")
        if existing.stale:
            _remove_pid_file(paths)

        try:
            with paths.log_file.open("ab") as log_stream:
                process = subprocess.Popen(
                    list(command),
                    stdin=subprocess.DEVNULL,
                    stdout=log_stream,
                    stderr=log_stream,
                    env=dict(env or os.environ),
                    cwd=cwd or os.getcwd(),
                    start_new_session=True,
                )
        except OSError as exc:
            raise DaemonError(f"Cannot start detached MINSH: {exc}") from exc

        try:
            _write_pid_file(paths, process.pid)
        except DaemonError:
            process.terminate()
            raise
        if _wait_for_startup(process):
            _remove_pid_file(paths)
            details = _tail_log(paths.log_file)
            suffix = f"\n{details}" if details else ""
            raise DaemonError(f"Detached MINSH exited during startup (exit code {process.returncode}).{suffix}")
        return process.pid
    finally:
        os.close(lock_fd)
        try:
            paths.lock_file.unlink()
        except FileNotFoundError:
            pass


def stop(paths: DaemonPaths, *, timeout: float = 5.0) -> DaemonStatus:
    """Stop the recorded process and remove its PID file."""
    status = inspect(paths)
    if not status.pid:
        if status.stale:
            _remove_pid_file(paths)
        return status
    if not status.running:
        _remove_pid_file(paths)
        return status

    try:
        os.kill(status.pid, signal.SIGTERM)
    except ProcessLookupError:
        _remove_pid_file(paths)
        return DaemonStatus(pid=status.pid, running=False, stale=True)
    except PermissionError as exc:
        raise DaemonError(f"Permission denied while stopping PID {status.pid}") from exc

    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if not _exists(status.pid):
            _remove_pid_file(paths)
            return DaemonStatus(pid=status.pid, running=False, stale=False)
        time.sleep(0.05)

    try:
        os.kill(status.pid, signal.SIGKILL)
    except ProcessLookupError:
        _remove_pid_file(paths)
        return DaemonStatus(pid=status.pid, running=False, stale=False)
    except PermissionError as exc:
        raise DaemonError(f"Permission denied while stopping PID {status.pid}") from exc
    if _wait_until_gone(status.pid, timeout=1.0):
        _remove_pid_file(paths)
        return DaemonStatus(pid=status.pid, running=False, stale=False)
    raise DaemonError(f"MINSH process {status.pid} did not stop")


def _exists(pid: int) -> bool:
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError as exc:
        raise DaemonError(f"Permission denied while checking PID {pid}") from exc
    except OSError as exc:
        if exc.errno == errno.ESRCH:
            return False
        if exc.errno == errno.EPERM:
            raise DaemonError(f"Permission denied while checking PID {pid}") from exc
        raise DaemonError(f"Cannot check PID {pid}: {exc}") from exc
    return not _is_zombie(pid)


def _is_zombie(pid: int) -> bool:
    """Treat an unreaped child process as stopped for lifecycle purposes."""
    proc_stat = Path(f"/proc/{pid}/stat")
    try:
        fields = proc_stat.read_text(encoding="ascii").split()
    except (OSError, UnicodeError):
        return False
    return len(fields) > 2 and fields[2] == "Z"


def _wait_for_startup(process: subprocess.Popen[object], *, timeout: float = 0.5) -> bool:
    """Return whether a child exited during the short startup observation window."""
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if process.poll() is not None:
            return True
        time.sleep(0.05)
    return process.poll() is not None


def _wait_until_gone(pid: int, *, timeout: float) -> bool:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if not _exists(pid):
            return True
        time.sleep(0.05)
    return not _exists(pid)


def _write_pid_file(paths: DaemonPaths, pid: int) -> None:
    """Atomically publish a private PID file."""
    fd, temporary_name = tempfile.mkstemp(prefix="server.pid.", dir=paths.state_dir)
    temporary = Path(temporary_name)
    try:
        os.fchmod(fd, 0o600)
        with os.fdopen(fd, "w", encoding="ascii") as stream:
            stream.write(f"{pid}\n")
        os.replace(temporary, paths.pid_file)
    except OSError as exc:
        try:
            temporary.unlink()
        except FileNotFoundError:
            pass
        raise DaemonError(f"Cannot write PID file: {paths.pid_file}") from exc


def _remove_pid_file(paths: DaemonPaths) -> None:
    try:
        paths.pid_file.unlink()
    except FileNotFoundError:
        pass


def _tail_log(path: Path, *, limit: int = 4000) -> str:
    try:
        return path.read_text(encoding="utf-8", errors="replace")[-limit:].strip()
    except OSError:
        return ""
