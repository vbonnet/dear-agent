#!/usr/bin/env bash
# Run the package without race instrumentation or inherited test filters.
# A successful package exit can still mean that the measurement was skipped.
set -euo pipefail
log="$(mktemp)"
trap 'rm -f "$log"' EXIT
GOFLAGS='' CI='' go test -race=false -short=false -p=1 -count=1 -timeout=5m -json "$1" |
  tee "$log" | jq -j 'select(.Action == "output") | .Output'
if ! jq -se 'any(.[]; .Test == "TestAdapter_Perf_Fetch10K" and .Action == "pass")' "$log" >/dev/null; then
  echo "SQLite latency check requires a passing TestAdapter_Perf_Fetch10K" >&2
  exit 1
fi
