#!/usr/bin/env bats
# Tests for scripts/install-deepsec-hook.sh: it owns one marked block in the
# pre-push hook and nothing else. The installed hook runs against a stub scan
# that records its arguments and exits with $SCAN_RC.

setup() {
    unset GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS GIT_TEMPLATE_DIR
    # A caller such as a git hook exports these, and they would point every git
    # command here at the caller's repository instead of the fixture.
    unset GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR GIT_INDEX_FILE GIT_PREFIX
    export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
    TEST_DIR="$(mktemp -d)"
    export GIT_TEMPLATE_DIR="$TEST_DIR/git-template"
    mkdir -p "$GIT_TEMPLATE_DIR"
    SCRIPT="$(cd "$(dirname "$BATS_TEST_FILENAME")/../.." && pwd)/scripts/install-deepsec-hook.sh"
    export CALLS="$TEST_DIR/calls"
    export SCAN_RC=0
    unset DEEPSEC_SKIP
    mkdir -p "$TEST_DIR/repo/scripts"
    git init -q "$TEST_DIR/repo"
    cd "$TEST_DIR/repo"
    HOOK=".git/hooks/pre-push"
    cat > scripts/deepsec-incremental.sh <<'STUB'
#!/usr/bin/env bash
{ printf '[%s]' "$@"; echo; } >> "$CALLS"
exit "$SCAN_RC"
STUB
    chmod +x scripts/deepsec-incremental.sh
}

teardown() {
    cd /
    rm -rf "$TEST_DIR"
}

blocks() {
    grep -c '>>> deepsec-incremental BEGIN' "$HOOK"
}

@test "installs an executable hook that scans softly" {
    run "$SCRIPT"
    [ "$status" -eq 0 ]
    [ -x "$HOOK" ]
    run "$HOOK"
    [ "$status" -eq 0 ]
    [ "$(cat "$CALLS")" = "[--since][origin/main][--soft]" ]
}

@test "--strict lets findings stop the push" {
    "$SCRIPT" --strict
    SCAN_RC=1 run "$HOOK"
    [ "$status" -eq 1 ]
    [ "$(cat "$CALLS")" = "[--since][origin/main]" ]
}

@test "DEEPSEC_SKIP skips one scan" {
    "$SCRIPT" --strict
    DEEPSEC_SKIP=1 SCAN_RC=1 run "$HOOK"
    [ "$status" -eq 0 ]
    [ ! -e "$CALLS" ]
}

@test "installing again replaces the block instead of adding one" {
    "$SCRIPT" --strict
    "$SCRIPT"
    [ "$(blocks)" -eq 1 ]
    "$HOOK"
    [ "$(cat "$CALLS")" = "[--since][origin/main][--soft]" ]
}

@test "keeps another tool's hook through install and uninstall" {
    mkdir -p .git/hooks
    printf '#!/usr/bin/env bash\necho other-tool\n' > "$HOOK"
    chmod +x "$HOOK"
    cp "$HOOK" "$TEST_DIR/before"
    "$SCRIPT"
    run "$HOOK"
    [[ "$output" == *"other-tool"* ]]
    [ -s "$CALLS" ]
    run "$SCRIPT" --uninstall
    [ "$status" -eq 0 ]
    cmp "$HOOK" "$TEST_DIR/before"
    run "$HOOK"
    [ "$status" -eq 0 ]
    [ "$output" = "other-tool" ]
}

@test "uninstall removes a hook that held nothing else" {
    "$SCRIPT"
    run "$SCRIPT" --uninstall
    [ "$status" -eq 0 ]
    [ ! -e "$HOOK" ]
}

@test "uninstall without a hook does nothing" {
    run "$SCRIPT" --uninstall
    [ "$status" -eq 0 ]
    [ ! -e "$HOOK" ]
}

@test "an unknown option changes nothing" {
    run "$SCRIPT" --strct
    [ "$status" -eq 2 ]
    [ ! -e "$HOOK" ]
}
