#!/bin/sh
# MINSH download protocol 1
# Copyright 2026 MINSH contributors
# SPDX-License-Identifier: Apache-2.0
# Install a verified binary, build from source, or set up a packaged client.
set -eu
dest="${MINSH_BIN_DIR:-$HOME/.local/bin}"
case "$dest" in /*) ;; *) echo "Use an absolute MINSH_BIN_DIR." >&2; exit 2 ;; esac
usage() {
    echo "Usage: $0 [--setup | --stage | /absolute/path/to/binary]" >&2
    exit 2
}
checksum() {
    if command -v sha256sum >/dev/null 2>&1; then
        digest=$(sha256sum < "$1")
    else
        digest=$(shasum -a 256 < "$1")
    fi
    if [ "${digest%% *}" != "$2" ] || [ -z "$2" ]; then
        echo "MINSH $3 checksum mismatch or missing checksum." >&2
        exit 1
    fi
}
download() {
    curl -q --proto '=https' --proto-redir '=https' -fsSL --connect-timeout 15 --max-time 300 -o "$2" "$base/$1"
}
base=
mode=${1:-}
case "$mode" in
    --setup|--stage)
        if [ "$mode" = --stage ]; then
            dest=${MINSH_BIN_DIR:-$HOME/.local/bin/next}
        fi
        case "$#" in
            1) ;;
            3) case "$2" in https://*) base=$2; pin=$3 ;; *) usage ;; esac ;;
            *) usage ;;
        esac ;;
    /*) [ "$#" -eq 1 ] || usage ;;
    '') [ "$#" -eq 0 ] || usage ;;
    *) usage ;;
esac
if [ -z "$base" ]; then
    here=$(CDPATH= cd "$(dirname "$0")" && pwd)
fi
if [ -e "$dest/minsh" ] || [ -L "$dest/minsh" ]; then
    echo "Existing minsh preserved. Set MINSH_BIN_DIR to a separate directory for the new version." >&2
    exit 1
fi
if [ "$mode" = --setup ] || [ "$mode" = --stage ]; then
    case "$(uname -s)-$(uname -m)" in
      Linux-x86_64)
        name=minsh-linux-amd64
        config="${XDG_CONFIG_HOME:-$HOME/.config}/minsh"
        state="${XDG_STATE_HOME:-$HOME/.local/state}/minsh"
        ;;
      Darwin-arm64)
        name=minsh-darwin-arm64
        config="$HOME/Library/Application Support/minsh"
        state="$config"
        ;;
      *) echo "No packaged MINSH client for this platform." >&2; exit 1 ;;
    esac
fi
if [ "$mode" = --setup ]; then
    for file in "$config/config.toml" "$state/device_identity.json" "$state"/device_identity.pending.*.json "$state/credentials.json"; do
        if [ -e "$file" ] || [ -L "$file" ]; then
            echo "Existing MINSH profile preserved. Use the installed client's config validate and doctor commands." >&2
            exit 1
        fi
    done
    if [ ! -t 0 ]; then
        echo "Run --setup from an interactive terminal." >&2
        exit 1
    fi
fi
mkdir -p "$dest"
temp=$(mktemp "$dest/.minsh-client.XXXXXXXX")
trap 'rm -f "$temp"' EXIT
trap 'exit 1' HUP INT TERM
if [ "$mode" = --setup ] || [ "$mode" = --stage ]; then
    if [ -n "$base" ]; then
        download SHA256SUMS "$temp"
        checksum "$temp" "$pin" manifest
        manifest=$temp
    else
        manifest=$here/SHA256SUMS
    fi
    expected=$(awk -v file="$name" '$2 == file && NF == 2 { print $1 }' "$manifest")
    if [ "${#expected}" -ne 64 ]; then
        echo "Missing or ambiguous checksum for $name." >&2
        exit 1
    fi
    if [ -n "$base" ]; then
        download "$name" "$temp"
    else
        cp "$here/$name" "$temp"
    fi
    checksum "$temp" "$expected" client
elif [ -n "$mode" ]; then
    cp "$mode" "$temp"
else
    (cd "$here/../client" && CGO_ENABLED=0 go build -mod=readonly -trimpath -buildvcs=false -o "$temp" ./cmd/minsh-client)
fi
chmod 0755 "$temp"
ln "$temp" "$dest/minsh"
rm -f "$temp"
trap - EXIT HUP INT TERM
echo "Installed $dest/minsh"
if [ "$mode" = --setup ]; then
    echo "Set up a new host. The client will run in this terminal after approval."
    "$dest/minsh" init || {
        echo "Setup stopped. Review your profile before retrying with '$dest/minsh init'." >&2
        exit 1
    }
    "$dest/minsh" config validate
    "$dest/minsh" login
    echo "Press Ctrl-C to stop. For automatic startup, then run:"
    printf '  "%s/minsh" service install\n  "%s/minsh" service start\n' "$dest" "$dest"
    exec "$dest/minsh" run
fi
