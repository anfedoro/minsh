#!/bin/sh
# Build the release only from the public source manifest.
set -eu
cd "$(dirname "$0")/.."
exec uv run --no-project --python 3.14 python -IB deploy/build.py
