#!/usr/bin/env bats

# Exercise Go's real event stream, including package success with no test pass.
setup() {
  command -v go >/dev/null || skip "requires the Go toolchain"
  script="$BATS_TEST_DIRNAME/../../scripts/check-live-tmux.sh"
  export GOWORK=off CI=true CI_SKIP_TMUX=true GOFLAGS='-short -run=Never'
  unset AGM_TEST_TMUX
  cd "$BATS_TEST_TMPDIR" || return
  mkdir -p agm/internal/tmux
  printf 'module example.org/fixture\n\ngo 1.22\n' >go.mod
  cat >agm/internal/tmux/events_test.go <<'GO'
package tmux

import (
    "os"
    "testing"
)

func TestEnabled(t *testing.T) {
    if testing.Short() || os.Getenv("CI_SKIP_TMUX") == "true" || os.Getenv("AGM_TEST_TMUX") != "1" {
        t.Skip("live tests disabled")
    }
}
func TestSkipped(t *testing.T) { t.Skip("fixture") }
func TestFailure(t *testing.T) { t.Fatal("fixture") }
func TestEnabledSibling(t *testing.T) { t.Fatal("outside the selection") }
GO
}

@test "live tmux gate selects only exact names and overrides inherited skips" {
  run bash "$script" TestEnabled
  [ "$status" -eq 0 ]
  [[ "$output" == *'PASS: TestEnabled '* ]]
}

@test "another pass cannot cover a skipped or absent live test" {
  for name in TestSkipped TestAbsent; do
    run bash "$script" TestEnabled "$name"
    [ "$status" -ne 0 ]
    [[ "$output" == *"$name"* ]]
  done
}

@test "a failed live test fails the step" {
  run bash "$script" TestFailure
  [ "$status" -ne 0 ]
  [[ "$output" == *'FAIL: TestFailure '* ]]
}

@test "no matches, empty selections and patterns cannot enable a suite" {
  run bash "$script" TestAbsent
  [ "$status" -ne 0 ]
  run bash "$script"
  [ "$status" -ne 0 ]
  run bash "$script" 'Test.*'
  [ "$status" -ne 0 ]
  [[ "$output" != *'RUN   Test'* ]]
}
