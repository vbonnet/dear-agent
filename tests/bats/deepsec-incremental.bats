#!/usr/bin/env bats
# Tests for scripts/deepsec-incremental.sh: which files it asks deepsec to
# scan, and what it does with deepsec's exit code. deepsec itself is a stub on
# PATH that records its arguments and exits with $DEEPSEC_RC.

setup() {
    unset GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS GIT_TEMPLATE_DIR
    # A caller such as a git hook exports these, and they would point every git
    # command here at the caller's repository instead of the fixture.
    unset GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR GIT_INDEX_FILE GIT_PREFIX
    export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
    TEST_DIR="$(mktemp -d)"
    export GIT_TEMPLATE_DIR="$TEST_DIR/git-template"
    mkdir -p "$GIT_TEMPLATE_DIR"
    SCRIPT="$(cd "$(dirname "$BATS_TEST_FILENAME")/../.." && pwd)/scripts/deepsec-incremental.sh"
    # The script falls back to a workspace under $HOME, so point it elsewhere.
    export HOME="$TEST_DIR/home"
    export CALLS="$TEST_DIR/calls"
    export DEEPSEC_RC=0
    mkdir -p "$HOME" "$TEST_DIR/bin" "$TEST_DIR/repo/sub"
    REPO="$(cd "$TEST_DIR/repo" && pwd -P)"
    git init -q "$REPO"
    write_stub "$TEST_DIR/bin/deepsec" global
    export PATH="$TEST_DIR/bin:$PATH"
    # Start below the root: the script has to find it.
    cd "$REPO/sub"
}

teardown() {
    cd /
    rm -rf "$TEST_DIR"
}

# write_stub PATH NAME creates a deepsec that records who ran, where, and each
# argument in its own brackets, so two arguments never look like one.
write_stub() {
    mkdir -p "$(dirname "$1")"
    cat > "$1" <<STUB
#!/usr/bin/env bash
{ printf '%s|%s|' "$2" "\$(pwd -P)"; printf '[%s]' "\$@"; echo; } >> "\$CALLS"
exit "\$DEEPSEC_RC"
STUB
    chmod +x "$1"
}

@test "scans the diff against origin/main by default" {
    run "$SCRIPT"
    [ "$status" -eq 0 ]
    [ "$(cat "$CALLS")" = "global|$REPO|[process][--diff][origin/main]" ]
}

@test "--since picks the base ref" {
    run "$SCRIPT" --since HEAD~1
    [ "$status" -eq 0 ]
    [ "$(cat "$CALLS")" = "global|$REPO|[process][--diff][HEAD~1]" ]
}

@test "--staged scans the index" {
    run "$SCRIPT" --staged
    [ "$status" -eq 0 ]
    [ "$(cat "$CALLS")" = "global|$REPO|[process][--diff-staged]" ]
}

@test "--working scans uncommitted files" {
    run "$SCRIPT" --working
    [ "$status" -eq 0 ]
    [ "$(cat "$CALLS")" = "global|$REPO|[process][--diff-working]" ]
}

@test "passes the comment path and unknown flags through" {
    run "$SCRIPT" --comment-out out.md --concurrency 2
    [ "$status" -eq 0 ]
    [ "$(cat "$CALLS")" = "global|$REPO|[process][--diff][origin/main][--comment-out][out.md][--concurrency][2]" ]
}

@test "prefers the repository's own workspace and points it at this checkout" {
    write_stub "$REPO/.deepsec/node_modules/.bin/deepsec" workspace
    run "$SCRIPT"
    [ "$status" -eq 0 ]
    [ "$(cat "$CALLS")" = "workspace|$REPO/.deepsec|[process][--diff][origin/main][--root][$REPO]" ]
}

@test "a workspace with no install falls back to the global deepsec" {
    mkdir -p "$REPO/.deepsec"
    run "$SCRIPT"
    [ "$status" -eq 0 ]
    [ "$(cat "$CALLS")" = "global|$REPO/.deepsec|[process][--diff][origin/main][--root][$REPO]" ]
}

@test "findings fail the run" {
    DEEPSEC_RC=1 run "$SCRIPT"
    [ "$status" -eq 1 ]
}

@test "--soft reports findings without failing" {
    DEEPSEC_RC=1 run "$SCRIPT" --soft
    [ "$status" -eq 0 ]
    [[ "$output" == *"findings present"* ]]
}

@test "--soft does not hide a scan that broke" {
    DEEPSEC_RC=2 run "$SCRIPT" --soft
    [ "$status" -eq 2 ]
}

@test "an option without its value is refused before any scan" {
    run "$SCRIPT" --since
    [ "$status" -ne 0 ]
    [[ "$output" == *"--since needs a ref"* ]]
    [ ! -e "$CALLS" ]
}

@test "a missing deepsec is an environment error, not a clean scan" {
    # Keep only what the script itself needs, so neither deepsec nor npx exists.
    mkdir "$TEST_DIR/minimal"
    ln -s "$(command -v git)" "$(command -v bash)" "$TEST_DIR/minimal/"
    PATH="$TEST_DIR/minimal" run "$SCRIPT" --soft
    [ "$status" -eq 2 ]
    [[ "$output" == *"no deepsec binary found"* ]]
}
