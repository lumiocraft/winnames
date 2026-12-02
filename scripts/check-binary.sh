#!/usr/bin/env bash
# Usage: check-binary.sh DIR   Fails if the binary is too big or starts slowly.
set -euo pipefail
dir=${1:-dist}; max_mb=${MAX_SIZE_MB:-40}; max_ms=${MAX_STARTUP_MS:-500}
bin="$dir/classload"; [ -f "$bin.exe" ] && bin="$bin.exe"
size=$(wc -c < "$bin"); echo "size_bytes=$size"
[ "$size" -le $((max_mb*1024*1024)) ] || { echo "binary over ${max_mb} MB"; exit 1; }
start=$(date +%s%N); "$bin" --version; end=$(date +%s%N)
ms=$(( (end-start)/1000000 )); echo "startup_ms=$ms"
[ "$ms" -le "$max_ms" ] || { echo "startup over ${max_ms} ms"; exit 1; }
