#!/usr/bin/env bash
# Smoke test on loopback only: help, plan, refusal of a non-local target, and a short run against the built-in mock.
set -euo pipefail
dir=${1:-dist}; bin="$PWD/$dir/classload"; [ -f "$bin.exe" ] && bin="$bin.exe"
export CLASSLOAD_HOME="${RUNNER_TEMP:-${TMPDIR:-/tmp}}/classload-smoke-$$"
mkdir -p "$CLASSLOAD_HOME"
"$bin" --help >/dev/null
"$bin" plan examples/local.yaml >/dev/null
# a non-local target must be refused (exit 4) without confirmation; .invalid never resolves
sed 's#http://localhost:8787#http://target.invalid#' examples/local.yaml > "$CLASSLOAD_HOME/remote.yaml"
set +e; "$bin" run "$CLASSLOAD_HOME/remote.yaml" >/dev/null 2>&1; rc=$?; set -e
[ "$rc" -eq 4 ] || { echo "expected refusal exit 4, got $rc"; exit 1; }
"$bin" mock >"$CLASSLOAD_HOME/mock.log" 2>&1 &
mock=$!
trap 'kill $mock 2>/dev/null || true' EXIT
for _ in $(seq 1 50); do grep -q "mock target" "$CLASSLOAD_HOME/mock.log" 2>/dev/null && break; sleep 0.2; done
"$bin" run examples/local.yaml > "$CLASSLOAD_HOME/run.out" 2>&1 || { tail -20 "$CLASSLOAD_HOME/run.out"; exit 1; }
grep -q "RESULT: passed" "$CLASSLOAD_HOME/run.out" || { tail -20 "$CLASSLOAD_HOME/run.out"; exit 1; }
echo "smoke ok"
