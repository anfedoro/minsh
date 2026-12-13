#!/bin/sh
# Use only after verifying the server bundle against a trusted digest.
set -eu
cd "$(dirname "$0")"
sha256sum -c SHA256SUMS
tag='@IMAGE@'
expected='@IMAGE_ID@'
current=$(docker image ls --no-trunc --quiet --filter "reference=$tag")
if [ -n "$current" ] && [ "$current" != "$expected" ]; then
    echo "An existing image uses $tag. No image was loaded." >&2
    exit 1
fi
if [ -z "$current" ]; then
    docker image load --input minsh-server.tar
fi
if [ "$(docker image inspect --format '{{.Id}}' "$tag")" != "$expected" ]; then
    echo "Unexpected MINSH image ID." >&2
    exit 1
fi
printf '%s %s\n' "$tag" "$expected"
