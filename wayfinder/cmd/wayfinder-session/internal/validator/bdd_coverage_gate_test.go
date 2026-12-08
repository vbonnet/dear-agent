package validator

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

func planDoneStatus(skips ...string) *status.StatusV2 {
	return &status.StatusV2{
		SchemaVersion:   status.SchemaVersion,
		CurrentWaypoint: status.PhaseV2Setup,
		SkipPhases:      skips,
		WaypointHistory: []status.WaypointHistory{
			{Name: status.PhaseV2Setup, Status: status.WaypointStatusV2Completed},
		},
	}
}

func writeGateFile(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

const gateSpec = `# Solution requirements

**DEMO-01** When a user saves, the system shall persist the record.

**DEMO-02** When a user deletes, the system shall remove the record.
`

func TestBuildStartWithoutCoverageConfigIsUngated(t *testing.T) {
	dir := t.TempDir()
	writeGateFile(t, dir, specRequirementsFile, gateSpec)
	if err := NewValidator(planDoneStatus()).CanStartPhase(status.PhaseV2Build, dir); err != nil {
		t.Fatalf("without %s BUILD must start as before, got %v", bddCoverageConfigFile, err)
	}
}

func TestBuildStartRejectsUncoveredRequirement(t *testing.T) {
	dir := t.TempDir()
	writeGateFile(t, dir, specRequirementsFile, gateSpec)
	writeGateFile(t, dir, "features/demo.feature", "Feature: Demo\n  @DEMO-01\n  Scenario: Save\n    Then ok\n")
	writeGateFile(t, dir, bddCoverageConfigFile, "features:\n  - features/*.feature\n")

	err := NewValidator(planDoneStatus()).CanStartPhase(status.PhaseV2Build, dir)
	if err == nil {
		t.Fatal("expected BUILD to be blocked while DEMO-02 has no scenario")
	}
	if !contains(err.Error(), "BDD coverage is incomplete") {
		t.Fatalf("unexpected error: %v", err)
	}
	var ve *ValidationError
	if !errors.As(err, &ve) || !contains(ve.Fix, "DEMO-02") {
		t.Fatalf("expected remediation naming DEMO-02, got %#v", err)
	}
}

func TestBuildStartPassesWithFullCoverage(t *testing.T) {
	dir := t.TempDir()
	writeGateFile(t, dir, specRequirementsFile, gateSpec)
	writeGateFile(t, dir, "features/demo.feature",
		"Feature: Demo\n  @DEMO-01 @DEMO-02\n  Scenario: Save and delete\n    When a user saves and deletes\n    Then the record is gone\n")
	writeGateFile(t, dir, bddCoverageConfigFile, "features:\n  - features/demo.feature\n")

	if err := NewValidator(planDoneStatus()).CanStartPhase(status.PhaseV2Build, dir); err != nil {
		t.Fatalf("expected BUILD to start with full coverage, got %v", err)
	}
}

func TestBuildStartRejectsInvalidCoverageConfig(t *testing.T) {
	dir := t.TempDir()
	writeGateFile(t, dir, specRequirementsFile, gateSpec)
	writeGateFile(t, dir, bddCoverageConfigFile, "features:\n  - missing/*.feature\n")

	err := NewValidator(planDoneStatus()).CanStartPhase(status.PhaseV2Build, dir)
	if err == nil || !contains(err.Error(), "matches no .feature file") {
		t.Fatalf("expected a config error, got %v", err)
	}
}

func TestBuildStartSkipsCoverageWhenProfileSkipsSpec(t *testing.T) {
	dir := t.TempDir()
	writeGateFile(t, dir, bddCoverageConfigFile, "features:\n  - missing/*.feature\n")
	st := planDoneStatus(status.PhaseV2Design, status.PhaseV2Spec, status.PhaseV2Plan)
	if err := NewValidator(st).CanStartPhase(status.PhaseV2Build, dir); err != nil {
		t.Fatalf("a profile without SPEC has nothing to cover, got %v", err)
	}
}
