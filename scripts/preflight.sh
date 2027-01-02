#!/usr/bin/env bash
# preflight.sh — run the same checks GitHub Actions CI runs, locally.
#
# Shift-left for the inner dev loop. CI on GitHub is not a substitute for
# running these gates before pushing — it is a backstop. See
# vbonnet/engram-research retrospectives/2026-05-27-ci-shift-left.md for why
# this script exists.
#
# Usage:
#   scripts/preflight.sh            # fast tier: vet + build + AI skills + lint
#   scripts/preflight.sh --tests    # fast tier + go test (no -race, no vuln)
#   scripts/preflight.sh --race     # fast tier + go test -race (no vuln)
#   scripts/preflight.sh --full     # add: race tests + ordinary performance SLA + govulncheck
#
# Exits non-zero on the first failing gate so a pre-push hook can chain it.

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

# Records the failing gate to $PREFLIGHT_GATE_LOG so callers (safe-pr) can name
# it. Streaming output already says what broke; a caller that only sees the
# exit status does not (ce-2sgej).
# shellcheck source=scripts/lib/preflight-gate.sh
source "$REPO_ROOT/scripts/lib/preflight-gate.sh"

# One cleanup list so a later gate adding a temp file does not silently replace
# an earlier gate's EXIT trap.
PREFLIGHT_TMP_FILES=()
cleanup_preflight_tmp() {
  if [[ ${#PREFLIGHT_TMP_FILES[@]} -gt 0 ]]; then
    rm -f "${PREFLIGHT_TMP_FILES[@]}"
  fi
}
trap cleanup_preflight_tmp EXIT

MODE="fast"
case "${1:-}" in
  --full) MODE="full" ;;
  --race) MODE="race" ;;
  --tests) MODE="tests" ;;
  --fast|"") MODE="fast" ;;
  -h|--help)
    sed -n '2,16p' "$0"
    exit 0
    ;;
  *)
    echo "preflight: unknown flag '$1' (try --fast | --tests | --race | --full)" >&2
    exit 2
    ;;
esac

# Pretty output that survives non-TTY CI capture.
if [[ -t 1 ]]; then
  G=$'\033[32m'; R=$'\033[31m'; Y=$'\033[33m'; B=$'\033[1m'; N=$'\033[0m'
else
  G=""; R=""; Y=""; B=""; N=""
fi

step() { printf '%s==> %s%s\n' "$B" "$*" "$N"; }
ok()   { printf '%s✓%s %s\n' "$G" "$N" "$*"; }
warn() { printf '%s!%s %s\n' "$Y" "$N" "$*"; }
fail() {
  printf '%s✗%s %s\n' "$R" "$N" "$*"
  preflight_record_gate "$*"
  exit 1
}

# Aborts on a gate that has already written its own report (with details), so
# the summary line does not overwrite the detail lines with a bare gate name.
fail_recorded() { printf '%s✗%s %s\n' "$R" "$N" "$*"; exit 1; }

# Full preflight requires an exclusive host-scoped advisory lease so that
# concurrent preflight-full runs across worktrees do not contend for memory,
# CPU, or disk caches.
LEASE_DIR="${PREFLIGHT_LEASE_DIR:-${_PREFLIGHT_LEASE_DIR:-${XDG_STATE_HOME:-$HOME/.local/state}/dear-agent}}"
LEASE_FILE="$LEASE_DIR/preflight-full.lock"
OWNER_FILE="$LEASE_DIR/preflight-full.owner"
LEASE_TIMEOUT="${PREFLIGHT_LEASE_TIMEOUT:-3600}"

format_owner_info() {
  if [[ -f "$OWNER_FILE" ]]; then
    local pid="" started="" worktree=""
    while IFS='=' read -r k v || [[ -n "$k" ]]; do
      case "$k" in
        PID) pid="$v" ;;
        STARTED) started="$v" ;;
        WORKTREE) worktree="$v" ;;
      esac
    done < "$OWNER_FILE"
    if [[ -n "$pid" && -n "$worktree" && -n "$started" ]]; then
      printf 'held by PID %s (%s) since %s' "$pid" "$worktree" "$started"
      return
    elif [[ -n "$pid" ]]; then
      printf 'held by PID %s' "$pid"
      return
    fi
  fi
  printf 'held by another process'
}

# Cleanup handler for owner metadata and temporary scan files.
cleanup_preflight() {
  if [[ -n "${OWNER_FILE:-}" && -f "$OWNER_FILE" ]]; then
    if grep -q "^PID=$$$" "$OWNER_FILE" 2>/dev/null; then
      rm -f "$OWNER_FILE" 2>/dev/null || true
    fi
  fi
  if [[ ${#PREFLIGHT_TMP_FILES[@]} -gt 0 ]]; then
    rm -f "${PREFLIGHT_TMP_FILES[@]}" 2>/dev/null || true
  fi
  if [[ -n "${TMP_VULN:-}" && -f "${TMP_VULN:-}" ]]; then
    rm -f "$TMP_VULN" 2>/dev/null || true
  fi
}
trap cleanup_preflight EXIT

if [[ "$MODE" == "full" ]]; then
  if [[ "${PREFLIGHT_LOCKED:-}" != "true" ]]; then
    mkdir -p "$LEASE_DIR"
    touch "$LEASE_FILE"
    ACQUIRED_FILE="$LEASE_DIR/preflight-full.acquired.$$"
    rm -f "$ACQUIRED_FILE"
    PREFLIGHT_INNER_PID_FILE="$LEASE_DIR/preflight-full.pid.$$"
    rm -f "$PREFLIGHT_INNER_PID_FILE"

    # shellcheck disable=SC2317,SC2329
    on_lease_cancel() {
      trap - INT TERM
      local owner_diag
      owner_diag="$(format_owner_info)"
      warn "cancelled while waiting for full-preflight lease (${owner_diag})"
      if [[ -f "${PREFLIGHT_INNER_PID_FILE:-}" ]]; then
        local inner_pid
        inner_pid=$(cat "$PREFLIGHT_INNER_PID_FILE" 2>/dev/null)
        if [[ -n "$inner_pid" ]]; then
          kill "$inner_pid" 2>/dev/null || true
        fi
      fi
      if [[ -n "${LOCK_PID:-}" ]]; then
        kill "$LOCK_PID" 2>/dev/null || true
        wait "$LOCK_PID" 2>/dev/null || true
      fi
      rm -f "$ACQUIRED_FILE" "${PREFLIGHT_INNER_PID_FILE:-}" 2>/dev/null || true
      exit 130
    }
    trap on_lease_cancel INT TERM

    export PREFLIGHT_LOCKED=true
    export PREFLIGHT_ACQUIRED_FILE="$ACQUIRED_FILE"
    export PREFLIGHT_INNER_PID_FILE="$PREFLIGHT_INNER_PID_FILE"

    if command -v lockf >/dev/null 2>&1; then
      if ! lockf -s -t 0 "$LEASE_FILE" true 2>/dev/null; then
        warn "waiting for full-preflight lease $(format_owner_info)..."
      fi
      lockf -s -k -t "$LEASE_TIMEOUT" "$LEASE_FILE" "$0" "$@" &
      LOCK_PID=$!
      set +e
      wait "$LOCK_PID"
      RC=$?
      set -e
    elif command -v flock >/dev/null 2>&1; then
      if flock --help 2>&1 | grep -q -- '-w'; then
        if ! flock -n -x "$LEASE_FILE" true 2>/dev/null; then
          warn "waiting for full-preflight lease $(format_owner_info)..."
        fi
        flock -x -w "$LEASE_TIMEOUT" "$LEASE_FILE" "$0" "$@" &
        LOCK_PID=$!
        set +e
        wait "$LOCK_PID"
        RC=$?
        set -e
      else
        flock "$LEASE_FILE" "$0" "$@" &
        LOCK_PID=$!
        elapsed=0
        while [[ ! -f "$ACQUIRED_FILE" ]]; do
          if [[ "$elapsed" -eq 0 ]]; then
            warn "waiting for full-preflight lease $(format_owner_info)..."
          fi
          sleep 0.2
          elapsed=$((elapsed + 1))
          if [[ "$elapsed" -ge $((LEASE_TIMEOUT * 5)) ]]; then
            kill "$LOCK_PID" 2>/dev/null || true
            fail "timed out waiting for full-preflight lease after ${LEASE_TIMEOUT}s ($(format_owner_info))"
          fi
          if ! kill -0 "$LOCK_PID" 2>/dev/null; then
            break
          fi
        done
        set +e
        wait "$LOCK_PID"
        RC=$?
        set -e
      fi
    else
      fail "neither lockf nor flock is available for lease serialization"
    fi

    if [[ ! -f "$ACQUIRED_FILE" ]]; then
      fail "timed out waiting for full-preflight lease after ${LEASE_TIMEOUT}s ($(format_owner_info))"
    fi
    rm -f "$ACQUIRED_FILE" "${PREFLIGHT_INNER_PID_FILE:-}" 2>/dev/null || true
    exit $RC
  else
    # Inner re-executed shell holding the lock
    if [[ -n "${PREFLIGHT_ACQUIRED_FILE:-}" ]]; then
      touch "$PREFLIGHT_ACQUIRED_FILE"
    fi
    if [[ -n "${PREFLIGHT_INNER_PID_FILE:-}" ]]; then
      echo "$$" > "$PREFLIGHT_INNER_PID_FILE"
    fi

    # Restore standard signal traps now that lease is acquired
    trap cleanup_preflight EXIT INT TERM

    cat > "$OWNER_FILE" <<EOF
PID=$$
STARTED=$(date -u +"%Y-%m-%dT%H:%M:%SZ")
WORKTREE=$REPO_ROOT
COMMAND=$0 $*
EOF
  fi
fi

# The lock command passes its open lease to everything that runs under it. This
# shell keeps the lease until it ends, but a daemon that a gate leaves behind,
# such as a tmux server, must not: it would hold the lease for good. "$@" has to
# be a function, so that Bash sets the descriptor aside instead of closing it.
without_lease() {
  local fd closed=""
  for fd in /dev/fd/*; do
    if [[ "$MODE" == "full" && "$fd" -ef "$LEASE_FILE" ]]; then
      closed+=" ${fd##*/}>&-"
    fi
  done
  eval '"$@"' "$closed"
}

# Mirror CI: GOWORK=off so we don't accidentally pull in unrelated modules.
export GOWORK=off

# golangci-lint takes a file lock at $TMPDIR/golangci-lint.lock on every run and
# exits 3 ("parallel golangci-lint is running") when it cannot acquire it. That
# lock is global to the host: it is scoped to neither the repository nor the
# checkout. safe-pr's own transaction lock is keyed on the worktree git dir, so
# it does not serialize two agents in different worktrees: both reach
# `make preflight-full` and one dies on the other's linter lock. A global lock
# in the shift-left gate wedges the tool everyone uses to open a PR.
#
# --allow-parallel-runners releases the lock. It is only safe when each run owns
# its cache, which is why the two settings below are a pair: isolating the cache
# alone does not help (the lock is not under the cache), and allowing parallel
# runners over one shared cache is the corruption case upstream warns about.
#
# The cache is keyed on this checkout rather than made unique per invocation, so
# it stays warm across runs in one worktree while never being shared with a
# concurrent run in another. Callers may override it.
: "${GOLANGCI_LINT_CACHE:=${XDG_CACHE_HOME:-$HOME/.cache}/dear-agent/golangci-lint/$(printf '%s' "$REPO_ROOT" | cksum | cut -d' ' -f1)}"
export GOLANGCI_LINT_CACHE

START_TS=$(date +%s)

run_gates() {
step "go mod download"
go mod download || fail "go mod download failed"
ok "modules ready"

step "go vet ./..."
go vet ./... || fail "go vet failed"
ok "vet clean"

step "go build ./..."
# CI also builds three binaries with ldflags into ./build/. We replicate that
# here so build-time errors hidden by output-name collisions surface locally.
mkdir -p build
GIT_COMMIT=$(git rev-parse --short HEAD 2>/dev/null || echo "local")
BUILD_DATE=$(date -u +"%Y-%m-%dT%H:%M:%SZ")
LDFLAGS="-s -w -X github.com/vbonnet/dear-agent/pkg/version.Version=local -X github.com/vbonnet/dear-agent/pkg/version.GitCommit=${GIT_COMMIT} -X github.com/vbonnet/dear-agent/pkg/version.BuildDate=${BUILD_DATE} -X github.com/vbonnet/dear-agent/pkg/version.BuiltBy=preflight"
go build -ldflags="${LDFLAGS}" -o build/agm ./agm/cmd/agm
go build -ldflags="${LDFLAGS}" -o build/agm-reaper ./agm/cmd/agm-reaper
go build -ldflags="${LDFLAGS}" -o build/agm-mcp-server ./agm/cmd/agm-mcp-server
go build ./...
ok "build clean"

step "validate tracked AI skills"
go run ./tools/skill-lint -repo . || fail "AI skill validation failed"
ok "AI skills valid"

step "make lint-instructions"
make lint-instructions || fail "active instruction policy integrity failed"
ok "active instruction policy guidance intact"

step "make lint-adrs"
make lint-adrs || fail "ADR identity/index/lifecycle contract failed"
ok "ADR identity/index/lifecycle contract intact"

step "make lint-headers"
make lint-headers || fail "doc header format validation failed"
ok "doc header format valid"

step "golangci-lint run ./..."
if ! command -v golangci-lint >/dev/null 2>&1; then
  fail "golangci-lint not installed. Run: brew install golangci-lint"
fi
# CI pins 'version: latest' in golangci-lint-action@v9. Local version may
# differ — drift between local and CI staticcheck versions has burned us
# before (SA5011 false-positives, PR #158). Surface the version so it's
# visible in the log.
LINT_VER="$(golangci-lint version 2>&1 | head -n 1 || true)"
warn "local linter: ${LINT_VER}"
warn "lint cache: ${GOLANGCI_LINT_CACHE}"
# Do not collapse the linter's exit codes. Exit 3 is "could not acquire the
# lock", and folding it into fail()'s exit 1 is what made months of lock
# collisions indistinguishable from real lint failures in safe-pr's audit log.
set +e
golangci-lint run --allow-parallel-runners --timeout=5m ./...
LINT_RC=$?
set -e
if [[ "$LINT_RC" -eq 3 ]]; then
  # Normalize the trailing slash: macOS sets TMPDIR with one, an unset TMPDIR
  # falls back to a bare /tmp, and naive concatenation prints /tmpgolangci-lint.lock.
  LOCK_DIR="${TMPDIR:-/tmp}"
  fail "golangci-lint could not acquire its lock (exit 3) despite --allow-parallel-runners. Another run is holding ${LOCK_DIR%/}/golangci-lint.lock; this is a tooling regression, not a lint failure."
elif [[ "$LINT_RC" -ne 0 ]]; then
  fail "lint failed (see above)"
fi
ok "lint clean"

step "complexity growth"
# golangci-lint reports only on changed lines, and gocyclo's finding sits on the
# func line, so the linter above can't see a function that grew inside its body.
go run ./tools/complexity-growth || fail "this change takes a function past the complexity limit (see above)"
ok "no function taken past the complexity limit"

step "verify AGM plugin hashes"
make plugin-verify-hashes || fail "AGM plugin content hashes are stale"
ok "AGM plugin hashes verified"

TEST_TIMEOUT="20m"
if [[ "$MODE" == "tests" || "$MODE" == "race" || "$MODE" == "full" ]]; then
  step "go test ./..."
  # Mirror ci.yml: CI_SKIP_TMUX=true on macOS, false on Linux. The tmux
  # tests assume an isolated tmux server; on a developer's macOS box
  # there's nearly always a stray attached tmux that turns these tests
  # into a flake parade (TmuxLock_CrossProcess et al — see
  # memory/dear-agent-ci-flakes.md). CI gets away with `false` only on
  # ubuntu where every job starts a fresh sandbox.
  if [[ "$(uname -s)" == "Darwin" ]]; then
    export CI_SKIP_TMUX=true
    warn "CI_SKIP_TMUX=true on macOS (mirrors ci.yml)"
  else
    export CI_SKIP_TMUX=false
  fi
  # --full and --race both use -race -count=1 (CI parity for data-race detection).
  # --tests skips -race for a faster contributor sanity check.
  TEST_LOG="$(mktemp)"
  PREFLIGHT_TMP_FILES+=("$TEST_LOG")
  if [[ "$MODE" == "full" || "$MODE" == "race" ]]; then
    preflight_run_go_tests "tests failed" "$TEST_LOG" \
      go test -race -count=1 -timeout="${TEST_TIMEOUT}" ./... || fail_recorded "tests failed"
  else
    preflight_run_go_tests "tests failed" "$TEST_LOG" \
      go test -count=1 -timeout="${TEST_TIMEOUT}" ./... || fail_recorded "tests failed"
  fi
  ok "tests pass"
fi

if [[ "$MODE" == "full" ]]; then
  step "go test ordinary performance SLA packages"
  # The broad full suite intentionally uses -race for data-race parity. Race
  # instrumentation distorts wall-clock latency, so re-run every package that
  # skips a wall-clock SLA under race as a required ordinary publication gate.
  # Serialize these latency-sensitive packages so they measure the code under
  # test rather than competing package test processes.
  # Clear inherited Go test flags as well as CI: GOFLAGS=-race, -short, -run,
  # or custom tags can otherwise skip the exact assertions this gate exists to
  # enforce while `go test` still exits successfully.
  SLA_LOG="$(mktemp)"
  PREFLIGHT_TMP_FILES+=("$SLA_LOG")
  preflight_run_go_tests "ordinary performance SLA tests failed" "$SLA_LOG" \
    env GOFLAGS='' CI='' go test -race=false -short=false -p=1 -count=1 -timeout="${TEST_TIMEOUT}" \
    ./pkg/workflow \
    ./agm/test/performance \
    ./internal/telemetry/enrichment \
    ./pkg/validation/scope ||
    fail_recorded "ordinary performance SLA tests failed"
  ok "ordinary performance SLAs pass"

  step "govulncheck ./..."
  GOVULNCHECK_BIN="$(command -v govulncheck || true)"
  if [[ -z "$GOVULNCHECK_BIN" ]]; then
    # `go install` writes to GOBIN when configured; only an empty GOBIN falls
    # back to the first GOPATH entry's bin directory.
    GO_TOOL_INSTALL_BIN="$(go env GOBIN)"
    if [[ -z "$GO_TOOL_INSTALL_BIN" ]]; then
      GOPATH_VALUE="$(go env GOPATH)"
      GO_TOOL_INSTALL_BIN="${GOPATH_VALUE%%:*}/bin"
    fi
    GOVULNCHECK_CANDIDATE="$GO_TOOL_INSTALL_BIN/govulncheck"
    if [[ -x "$GOVULNCHECK_CANDIDATE" ]]; then
      GOVULNCHECK_BIN="$GOVULNCHECK_CANDIDATE"
    fi
  fi
  if [[ -z "$GOVULNCHECK_BIN" ]]; then
    fail "govulncheck not installed. Run: go install golang.org/x/vuln/cmd/govulncheck@latest"
  fi
  if ! command -v jq >/dev/null 2>&1; then
    fail "jq not installed. Run: brew install jq"
  fi
  # Mirror ci.yml package-scan mode and its reviewed not-called/module-only
  # findings. GO-2025-3884 is gorilla/csrf pulled in via tailscale.com/client/web.
  # GO-2026-5932 marks x/crypto/openpgp unmaintained with no fixed release;
  # govulncheck confirms this repository imports no affected package or symbol.
  # `mktemp` with no arg is portable across macOS BSD and GNU; using a
  # `-t prefix.XXX.json` template tripping GNU mktemp's "must end in XXX"
  # rule is not worth the prettier filename.
  TMP_VULN=$(mktemp)
  PREFLIGHT_TMP_FILES+=("$TMP_VULN")
  # govulncheck exit codes: 0 = no findings, 3 = findings (allowlisted or
  # not). Anything else (compile error, panic, module load failure) is a
  # real failure we must not mask. A blanket `|| true` would let those
  # silently pass through with $TMP_VULN empty and jq returning "no
  # findings" — a security-critical false-positive.
  VULN_EXIT=0
  "$GOVULNCHECK_BIN" -format json -scan package ./... > "$TMP_VULN" || VULN_EXIT=$?
  if [[ $VULN_EXIT -ne 0 && $VULN_EXIT -ne 3 ]]; then
    fail "govulncheck failed to run (exit code $VULN_EXIT)"
  fi
  unhandled=$(jq -c \
    --argjson allow '["GO-2025-3884", "GO-2026-5932"]' \
    'select(.finding != null)
     | select(.finding.osv as $id | $allow | index($id) | not)
     | .finding' \
    "$TMP_VULN")
  if [[ -n "$unhandled" ]]; then
    echo "$unhandled"
    fail "govulncheck found unallowed vulnerabilities"
  fi
  ok "no unallowed vulns"
fi
}
without_lease run_gates

END_TS=$(date +%s)
ELAPSED=$((END_TS - START_TS))
printf '\n%s✓ preflight %s passed in %ss%s\n' "$G$B" "$MODE" "$ELAPSED" "$N"
