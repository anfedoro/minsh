"""MINSH Server."""

from importlib.metadata import PackageNotFoundError, version
from pathlib import Path

try:
    __version__ = version("minsh-server")
except PackageNotFoundError:
    __version__ = "dev"


def build_identity() -> str:
    """Report package provenance independently of runtime settings."""
    try:
        digest = Path(__file__).with_name("source.sha256").read_text("ascii").strip()
    except FileNotFoundError:
        return f"{__version__} (source local)"
    if len(digest) != 64 or not set(digest) <= set("0123456789abcdef"):
        raise ValueError("Invalid source identifier")
    return f"{__version__} (source sha256:{digest})"
