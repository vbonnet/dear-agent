package commands

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// TestStartBuildRejectsMalformedCoverageConfig drives the real start-phase
// command, so a broken .bddcoverage.yml is shown to stop BUILD at the CLI and
// not only inside the validator.
func TestStartBuildRejectsMalformedCoverageConfig(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string){
		"invalid YAML": func(t *testing.T, dir string) { writeCoverageFile(t, dir, ".bddcoverage.yml", "features: [unclosed\n") },
		"unknown field": func(t *testing.T, dir string) {
			writeCoverageFile(t, dir, ".bddcoverage.yml", "feature:\n  - demo.feature\n")
		},
		"empty file": func(t *testing.T, dir string) { writeCoverageFile(t, dir, ".bddcoverage.yml", "") },
		"empty list": func(t *testing.T, dir string) { writeCoverageFile(t, dir, ".bddcoverage.yml", "features: []\n") },
		"second document": func(t *testing.T, dir string) {
			writeCoverageFile(t, dir, ".bddcoverage.yml", "features:\n  - demo.feature\n---\nfeaturez: [oops\n")
		},
		"no match": func(t *testing.T, dir string) {
			writeCoverageFile(t, dir, ".bddcoverage.yml", "features:\n  - missing/*.feature\n")
		},
		"misspelled name": func(t *testing.T, dir string) {
			writeCoverageFile(t, dir, ".bddcoverage.yaml", "features:\n  - demo.feature\n")
		},
		"dangling link": func(t *testing.T, dir string) {
			if err := os.Symlink(filepath.Join(dir, "gone.yml"), filepath.Join(dir, ".bddcoverage.yml")); err != nil {
				t.Skip("symlinks unavailable:", err)
			}
		},
	}
	for name, setup := range cases {
		runStartBuildWithCoverage(t, name, setup, true)
	}
	// Control: the same project with a valid config is not refused by the gate.
	runStartBuildWithCoverage(t, "valid config", func(t *testing.T, dir string) {
		writeCoverageFile(t, dir, ".bddcoverage.yml", "features:\n  - demo.feature\n")
	}, false)
}

func runStartBuildWithCoverage(t *testing.T, name string, setup func(*testing.T, string), wantRefused bool) {
	t.Helper()
	{
		t.Run(name, func(t *testing.T) {
			projectDir := t.TempDir()
			previousProjectDir, previousAllowDirty := projectDirectory, allowDirty
			projectDirectory, allowDirty = projectDir, true
			t.Cleanup(func() { projectDirectory, allowDirty = previousProjectDir, previousAllowDirty })

			st := status.NewStatusV2("coverage-config", "feature", "M")
			for _, phase := range []string{status.PhaseV2Charter, status.PhaseV2Problem, status.PhaseV2Research,
				status.PhaseV2Design, status.PhaseV2Spec, status.PhaseV2Plan, status.PhaseV2Setup} {
				st.UpdatePhase(phase, status.PhaseStatusCompleted, "")
				st.SetCurrentPhase(phase)
			}
			if err := status.WriteV2ToDir(st, projectDir); err != nil {
				t.Fatalf("seed status: %v", err)
			}
			writeCoverageFile(t, projectDir, "SPEC-solution-requirements.md",
				"**DEMO-01** When a user saves, the system shall persist the record.\n")
			writeCoverageFile(t, projectDir, "demo.feature",
				"Feature: Demo\n  @DEMO-01\n  Scenario: Save\n    Then ok\n")
			setup(t, projectDir)

			cmd := &cobra.Command{}
			cmd.SetContext(context.Background())
			err := runStartPhase(cmd, []string{status.PhaseV2Build})
			refused := err != nil && strings.Contains(err.Error(), "BDD coverage")
			if refused != wantRefused {
				t.Fatalf("coverage refusal = %v, want %v (err: %v)", refused, wantRefused, err)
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
