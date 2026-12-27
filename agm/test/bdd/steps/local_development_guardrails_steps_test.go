package steps

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSafePRBDDLockParserAcceptsUnixAndWindowsLineEndings(t *testing.T) {
	root := filepath.Join(t.TempDir(), "worktree")
	porcelain := "worktree " + filepath.Join(filepath.Dir(root), "repo") + "\nHEAD abc\n\n" +
		"worktree " + root + "\nHEAD def\nlocked bdd-owner\n"

	for _, test := range []struct {
		name       string
		lineEnding string
	}{
		{name: "LF", lineEnding: "\n"},
		{name: "CRLF", lineEnding: "\r\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			locked, reason, err := parseSafePRBDDLockState(root, strings.ReplaceAll(porcelain, "\n", test.lineEnding))
			if err != nil {
				t.Fatal(err)
			}
			if !locked || reason != "bdd-owner" {
				t.Fatalf("worktree lock = locked:%t reason:%q", locked, reason)
			}
		})
	}
}

func TestMissingNamedGoTestRuns(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		output string
		want   []string
	}{
		{
			name: "all exact top-level tests ran",
			output: "=== RUN   TestCommandRegression\n" +
				"--- PASS: TestCommandRegression (0.00s)\n" +
				"=== RUN   TestInternalRegression\r\n" +
				"--- PASS: TestInternalRegression (0.00s)\r\n",
		},
		{
			name:   "missing regression is reported",
			output: "=== RUN   TestCommandRegression\n",
			want:   []string{"TestInternalRegression"},
		},
		{
			name:   "subtest marker is not an exact regression run",
			output: "=== RUN   TestInternalRegression/subcase\n",
			want:   []string{"TestCommandRegression", "TestInternalRegression"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := missingNamedGoTestRuns(tt.output, "TestCommandRegression", "TestInternalRegression")
			if !slices.Equal(got, tt.want) {
				t.Fatalf("missingNamedGoTestRuns() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestMinuteConstant(t *testing.T) {
	source := `const (
	goListCommandTimeout = 5 * time.Minute
)`
	minutes, err := minuteConstant(source, "goListCommandTimeout")
	if err != nil {
		t.Fatal(err)
	}
	if minutes != 5 {
		t.Fatalf("minuteConstant() = %d, want 5", minutes)
	}
	if _, err := minuteConstant(source, "goTestCommandTimeout"); err == nil {
		t.Fatal("missing minute constant should fail")
	}
}

func TestWorkflowJobTimeoutMinutesScopesToNamedJob(t *testing.T) {
	source := `jobs:
  ci:
    timeout-minutes: 30
  integration-tests:
    name: Integration Tests (affected)
    # Preserve room around nested command deadlines.
    timeout-minutes: 40
    steps:
      - run: go test ./...
  next-job:
    timeout-minutes: 15
`
	minutes, err := workflowJobTimeoutMinutes([]byte(source), "integration-tests")
	if err != nil {
		t.Fatal(err)
	}
	if minutes != 40 {
		t.Fatalf("workflowJobTimeoutMinutes() = %d, want 40", minutes)
	}
	if _, err := workflowJobTimeoutMinutes([]byte(source), "missing-job"); err == nil {
		t.Fatal("missing workflow job should fail")
	}
}

func TestWorkflowJobTimeoutMinutesStaysWithinNamedJob(t *testing.T) {
	tests := []struct {
		name     string
		workflow string
		want     int
		wantErr  bool
	}{
		{
			name: "reads named job timeout",
			workflow: "jobs:\n" +
				"  integration-tests:\n" +
				"    runs-on: ubuntu-latest\n" +
				"    timeout-minutes: 100\n" +
				"  next-job:\n" +
				"    timeout-minutes: 200\n",
			want: 100,
		},
		{
			name: "does not borrow next job timeout",
			workflow: "jobs:\n" +
				"  integration-tests:\n" +
				"    runs-on: ubuntu-latest\n" +
				"  next-job:\n" +
				"    timeout-minutes: 200\n",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := workflowJobTimeoutMinutes([]byte(tc.workflow), "integration-tests")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("workflowJobTimeoutMinutes = %d, want missing-timeout error", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("workflowJobTimeoutMinutes = %d, want %d", got, tc.want)
			}
		})
	}
}

// TestSourceHasRaceSuppressedSLARequiresStructuralMarker proves discovery
// keys off the fixed raceSkippedSLAMarker token, not the human-readable
// skip/log wording next to it — so rewording a skip message (which used to
// be one of several recognized sentences) can no longer silently drop a
// package from "every race-skipped SLA published to preflight.sh" coverage.
// See docs/policies/harness-hygiene.ai.md#L31-L32.
func TestSourceHasRaceSuppressedSLARequiresStructuralMarker(t *testing.T) {
	for _, test := range []struct {
		name   string
		source string
		want   bool
	}{
		{
			name:   "marker with arbitrary skip wording",
			source: `if race` + `Enabled { /* SLA-RACE-SKIP */ t.Skip("some new phrasing nobody has seen before") }`,
			want:   true,
		},
		{
			name:   "marker with arbitrary log wording",
			source: `if race` + `Enabled { /* SLA-RACE-SKIP */ t.Log("latency is only observed, not enforced, right now") }`,
			want:   true,
		},
		{
			name:   "marker without race guard",
			source: `/* SLA-RACE-SKIP */ t.Skip("wall-clock parser latency is enforced without race instrumentation")`,
		},
		{
			name:   "race guard without SLA marker",
			source: `if race` + `Enabled { t.Skip("unrelated test") }`,
		},
		{
			name:   "race guard with old recognized prose but no marker",
			source: `if race` + `Enabled { t.Skip("wall-clock parser latency is enforced without race instrumentation") }`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := sourceHasRaceSuppressedSLA(test.source); got != test.want {
				t.Fatalf("sourceHasRaceSuppressedSLA() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestFullPreflightDiscoversEveryRaceSuppressedSLAPackage(t *testing.T) {
	state := &localDevGuardrailState{}
	ctx := context.WithValue(context.Background(), localDevGuardrailStateKey{}, state)
	if err := fullPreflightOrdinaryPerformanceGateIsConfigured(ctx); err != nil {
		t.Fatal(err)
	}

	if err := agmValidatesRaceSkippedWallClockSLACoverage(ctx); err != nil {
		t.Fatal(err)
	}
	if err := everyRaceSkippedSLAPackageShouldRunWithoutRaceInstrumentation(ctx); err != nil {
		t.Fatal(err)
	}

	// A newly covered package needs no edit here. Removing any actual
	// package from the ordinary run must identify that specific omission.
	covered := state.ordinarySLAPackages
	for i, pkg := range covered {
		state.ordinarySLAPackages = slices.Delete(slices.Clone(covered), i, i+1)
		err := everyRaceSkippedSLAPackageShouldRunWithoutRaceInstrumentation(ctx)
		if err == nil || !strings.Contains(err.Error(), pkg) {
			t.Errorf("omitting %s from the ordinary run: got %v", pkg, err)
		}
	}
}

func TestValidateGoToolInstallResolutionHonorsGOBINBeforeGOPATH(t *testing.T) {
	valid := strings.Join([]string{
		`GOVULNCHECK_BIN="$(command -v govulncheck || true)"`,
		`GO_TOOL_INSTALL_BIN="$(go env GOBIN)"`,
		`if [[ -z "$GO_TOOL_INSTALL_BIN" ]]; then`,
		`GOPATH_VALUE="$(go env GOPATH)"`,
		`GO_TOOL_INSTALL_BIN="${GOPATH_VALUE%%:*}/bin"`,
		`GOVULNCHECK_CANDIDATE="$GO_TOOL_INSTALL_BIN/govulncheck"`,
		`[[ -x "$GOVULNCHECK_CANDIDATE" ]]`,
		`GOVULNCHECK_BIN="$GOVULNCHECK_CANDIDATE"`,
		`"$GOVULNCHECK_BIN" -format json -scan package ./...`,
	}, "\n")

	if err := validateGoToolInstallResolution(valid); err != nil {
		t.Fatalf("valid resolution contract rejected: %v", err)
	}

	for _, test := range []struct {
		name   string
		source string
	}{
		{
			name:   "missing configured GOBIN",
			source: strings.Replace(valid, `GO_TOOL_INSTALL_BIN="$(go env GOBIN)"`, "", 1),
		},
		{
			name: "GOPATH probed before GOBIN",
			source: strings.Replace(
				valid,
				"GO_TOOL_INSTALL_BIN=\"$(go env GOBIN)\"\n"+
					"if [[ -z \"$GO_TOOL_INSTALL_BIN\" ]]; then\n"+
					"GOPATH_VALUE=\"$(go env GOPATH)\"",
				"GOPATH_VALUE=\"$(go env GOPATH)\"\n"+
					"GO_TOOL_INSTALL_BIN=\"$(go env GOBIN)\"\n"+
					"if [[ -z \"$GO_TOOL_INSTALL_BIN\" ]]; then",
				1,
			),
		},
		{
			name:   "whole GOPATH list used as directory",
			source: strings.Replace(valid, `GO_TOOL_INSTALL_BIN="${GOPATH_VALUE%%:*}/bin"`, `GO_TOOL_INSTALL_BIN="$GOPATH_VALUE/bin"`, 1),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := validateGoToolInstallResolution(test.source); err == nil {
				t.Fatal("invalid resolution contract accepted")
			}
		})
	}
}
