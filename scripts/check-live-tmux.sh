#!/usr/bin/env bash
# Only opt in tests that use private sockets. A skipped test can leave go test green.
set -euo pipefail
tests=(
  TestNewSessionCleansProvisionalSessionWhenFinalNameExists
  TestNewSession_WorkDirHonored
)
: "${tests[0]:?at least one live test required}"
pattern=$(IFS='|'; echo "${tests[*]}")
log=$(mktemp)
trap 'rm -f "$log"' EXIT
GOFLAGS='' CI_SKIP_TMUX=false AGM_TEST_TMUX=1 go test -count=1 -timeout=2m -json -run "^($pattern)$" ./agm/internal/tmux |
  tee "$log" | jq -j 'select(.Action == "output") | .Output'
jq -se --arg tests "$pattern" '
  ($tests | split("|")) - [.[] | select(.Action == "pass") | .Test]
  | if length == 0 then true else error("Missing live tmux passes: \(join(", "))") end
' "$log" >/dev/null
