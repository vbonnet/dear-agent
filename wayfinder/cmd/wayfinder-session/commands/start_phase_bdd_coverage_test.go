package commands

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cucumber/godog"
	"github.com/spf13/cobra"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

const (
	coverageSpec    = "**DEMO-01** When a user saves, the system shall persist the record.\n"
	coveringFeature = "Feature: Demo\n  @DEMO-01\n  Scenario: Save\n    When a user saves\n    Then the record is persisted\n"
)

// TestStartBuildCoverageGate drives the real start-phase command, so the
// BUILD-start coverage gate (WAY-20) is shown on the CLI path and not only
// inside the validator. Each case checks the outcome of the transition
// itself: a refusal must name the coverage gate, and a success must leave
// BUILD in progress.
func TestStartBuildCoverageGate(t *testing.T) {
	type tc struct {
		skipSpec   bool
		setup      func(t *testing.T, dir string)
		wantRefuse string // "" means BUILD must start
	}
	writeCfg := func(body string) func(*testing.T, string) {
		return func(t *testing.T, dir string) { writeCoverageFile(t, dir, ".bddcoverage.yml", body) }
	}
	cases := map[string]tc{
		"invalid YAML":    {setup: writeCfg("features: [unclosed\n"), wantRefuse: "BDD coverage check could not run"},
		"unknown field":   {setup: writeCfg("feature:\n  - demo.feature\n"), wantRefuse: "BDD coverage check could not run"},
		"empty file":      {setup: writeCfg(""), wantRefuse: "BDD coverage check could not run"},
		"empty list":      {setup: writeCfg("features: []\n"), wantRefuse: "BDD coverage check could not run"},
		"no match":        {setup: writeCfg("features:\n  - missing/*.feature\n"), wantRefuse: "BDD coverage check could not run"},
		"second document": {setup: writeCfg("features:\n  - demo.feature\n---\nfeaturez: [oops\n"), wantRefuse: "BDD coverage check could not run"},
		"misspelled name": {
			setup: func(t *testing.T, dir string) {
				writeCoverageFile(t, dir, ".bddcoverage.yaml", "features:\n  - demo.feature\n")
			},
			wantRefuse: "BDD coverage check could not run",
		},
		"dangling link": {
			setup: func(t *testing.T, dir string) {
				if err := os.Symlink(filepath.Join(dir, "gone.yml"), filepath.Join(dir, ".bddcoverage.yml")); err != nil {
					t.Skip("symlinks unavailable:", err)
				}
			},
			wantRefuse: "BDD coverage check could not run",
		},
		"uncovered requirement": {
			setup: func(t *testing.T, dir string) {
				writeCoverageFile(t, dir, "demo.feature", "Feature: Demo\n  Scenario: Untagged\n    Then ok\n")
				writeCfg("features:\n  - demo.feature\n")(t, dir)
			},
			wantRefuse: "BDD coverage is incomplete",
		},
		"tags without runner evidence": {
			setup:      writeCfg("features: [demo.feature]\n"),
			wantRefuse: ".bddcoverage.ndjson",
		},
		"full coverage": {
			setup: func(t *testing.T, dir string) {
				writeCfg("features: [demo.feature]\n")(t, dir)
				suite := godog.TestSuite{
					Options: &godog.Options{
						Paths:  []string{filepath.Join(dir, "demo.feature")},
						Format: "events:" + filepath.Join(dir, ".bddcoverage.ndjson"),
						Strict: true,
					},
					ScenarioInitializer: func(sc *godog.ScenarioContext) {
						path := filepath.Join(dir, "record")
						sc.When(`^a user saves$`, func() error {
							return os.WriteFile(path, []byte("saved"), 0o600)
						})
						sc.Then(`^the record is persisted$`, func() error {
							_, err := os.Stat(path)
							return err
						})
					},
				}
				if code := suite.Run(); code != 0 {
					t.Fatalf("strict demo suite exited with %d", code)
				}
			},
		},
		"no config": {setup: func(*testing.T, string) {}},
		"SPEC skipped by profile": {
			skipSpec: true,
			setup: func(t *testing.T, dir string) {
				writeCoverageFile(t, dir, "demo.feature", "Feature: Demo\n  Scenario: Untagged\n    Then ok\n")
				writeCfg("features: [unclosed\n")(t, dir)
			},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			projectDir := t.TempDir()
			previousProjectDir, previousAllowDirty := projectDirectory, allowDirty
			projectDirectory, allowDirty = projectDir, true
			t.Cleanup(func() { projectDirectory, allowDirty = previousProjectDir, previousAllowDirty })

			st := status.NewStatusV2("coverage-gate", "feature", "M")
			phases := []string{status.PhaseV2Charter, status.PhaseV2Problem, status.PhaseV2Research,
				status.PhaseV2Design, status.PhaseV2Spec, status.PhaseV2Plan, status.PhaseV2Setup}
			if c.skipSpec {
				st.SkipPhases = []string{status.PhaseV2Spec}
				phases = slices.DeleteFunc(phases, func(p string) bool { return p == status.PhaseV2Spec })
			}
			for _, phase := range phases {
				st.UpdatePhase(phase, status.PhaseStatusCompleted, "")
				st.SetCurrentPhase(phase)
			}
			if err := status.WriteV2ToDir(st, projectDir); err != nil {
				t.Fatalf("seed status: %v", err)
			}
			writeCoverageFile(t, projectDir, "SPEC-solution-requirements.md", coverageSpec)
			writeCoverageFile(t, projectDir, "demo.feature", coveringFeature)
			c.setup(t, projectDir)

			cmd := &cobra.Command{}
			cmd.SetContext(context.Background())
			err := runStartPhase(cmd, []string{status.PhaseV2Build})

			if c.wantRefuse != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantRefuse) {
					t.Fatalf("expected start-phase BUILD to be refused with %q, got %v", c.wantRefuse, err)
				}
				// A refusal must leave the saved session exactly as seeded.
				after, readErr := status.ParseV2FromDir(projectDir)
				if readErr != nil {
					t.Fatalf("re-read status: %v", readErr)
				}
				if got, want := after.GetCurrentWaypoint(), st.GetCurrentWaypoint(); got != want {
					t.Fatalf("refused start moved the current phase from %q to %q", want, got)
				}
				if got, want := after.GetPhaseStatus(status.PhaseV2Build), st.GetPhaseStatus(status.PhaseV2Build); got != want {
					t.Fatalf("refused start changed BUILD status from %q to %q", want, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("expected BUILD to start, got %v", err)
			}
			after, err := status.ParseV2FromDir(projectDir)
			if err != nil {
				t.Fatalf("re-read status: %v", err)
			}
			if got := after.GetPhaseStatus(status.PhaseV2Build); got != status.PhaseStatusInProgress {
				t.Fatalf("expected BUILD in progress after start-phase, got %q", got)
			}
		})
	}
}

func writeCoverageFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
