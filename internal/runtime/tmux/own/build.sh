#!/bin/sh
# make tmux-linux-<arch>: builds attn's own tmux for Linux on arch (amd64,
# arm64) by the Dockerfile beside this, which needs Docker, and writes
# linux-<arch>.gz and its .sha256 here. The ones there go first, so a recipe
# that makes neither can't pass for one that made the same.
set -eu
cd "$(dirname "$0")"
rm -f "linux-$1.gz" "linux-$1.sha256"
docker build --platform "linux/$1" --output . - <Dockerfile
