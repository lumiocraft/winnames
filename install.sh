#!/usr/bin/env sh
# Installs a classload binary you already built or downloaded. Verifies sha256 first.
# Usage: ./install.sh PATH_TO_BINARY SHA256 [DEST_DIR]
set -eu
bin=${1:?binary path}; want=${2:?expected sha256}; dest=${3:-$HOME/.local/bin}
if command -v sha256sum >/dev/null 2>&1; then got=$(sha256sum "$bin" | cut -d' ' -f1); else got=$(shasum -a 256 "$bin" | cut -d' ' -f1); fi
[ "$got" = "$want" ] || { echo "sha256 mismatch"; exit 1; }
mkdir -p "$dest"; install -m 755 "$bin" "$dest/classload"
echo "installed to $dest/classload"
