package validator

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/vbonnet/dear-agent/internal/earsbdd"
	"github.com/vbonnet/dear-agent/internal/reqcoverage"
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

func coverageEvents(dir, path, tags string, bind func(*godog.ScenarioContext)) int {
	suite := godog.TestSuite{
		ScenarioInitializer: bind,
		Options: &godog.Options{
			Paths: []string{path}, Tags: tags, Strict: true, Format: "events:" + filepath.Join(dir, ".bddcoverage.ndjson"),
		},
	}
	return suite.Run()
}

func TestBuildStartRequiresRunnerEvidence(t *testing.T) {
	const feature = `Feature: Demo
  @DEMO-01 @DEMO-02
  Scenario: Save and delete
    When a user saves and deletes
    Then the record is gone
`
	reqs, err := earsbdd.Extract(specRequirementsFile, strings.NewReader(gateSpec))
	if err != nil {
		t.Fatal(err)
	}
	generated := earsbdd.Generate(specRequirementsFile, reqs).Content
	for _, tc := range []struct {
		name, body, wantError          string
		otherPath, missing, stale, red bool
		removeEvent                    string
	}{
		{name: "bound steps", body: feature},
		{name: "failing assertion before implementation", body: feature, red: true},
		{name: "missing run", body: feature, missing: true, wantError: ".bddcoverage.ndjson"},
		{name: "different file with identical content", body: feature, otherPath: true, wantError: "demo.feature"},
		{name: "generated but unbound", body: generated, wantError: "unbound"},
		{name: "changed since run", body: feature, stale: true, wantError: "changed"},
		{name: "incomplete event stream", body: feature, removeEvent: "TestRunFinished", wantError: "incomplete"},
		{name: "green without binding evidence", body: feature, removeEvent: "StepDefinitionFound", wantError: "unbound"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			const rel = "features/demo.feature"
			writeGateFile(t, dir, specRequirementsFile, gateSpec)
			writeGateFile(t, dir, rel, tc.body)
			writeGateFile(t, dir, bddCoverageConfigFile, "features: [features/demo.feature]\n")
			if !tc.missing {
				discovery := filepath.Join(dir, "features")
				if tc.otherPath {
					discovery = filepath.Join(dir, "different")
					writeGateFile(t, discovery, "demo.feature", tc.body)
				}
				code := coverageEvents(dir, discovery, "", func(ctx *godog.ScenarioContext) {
					ctx.When(`^a user saves and deletes$`, func() {})
					ctx.Then(`^the record is gone$`, func() error {
						if tc.red {
							return errors.New("record still exists")
						}
						return nil
					})
				})
				if (code != 0) != (tc.red || tc.body == generated) || code > 1 {
					t.Fatalf("unexpected strict runner exit %d", code)
				}
				if tc.removeEvent != "" {
					events, err := os.ReadFile(filepath.Join(dir, ".bddcoverage.ndjson"))
					if err != nil {
						t.Fatal(err)
					}
					first, rest, found := strings.Cut(string(events), `{"event":"`+tc.removeEvent+`"`)
					if !found {
						t.Fatalf("runner did not emit %s", tc.removeEvent)
					}
					_, rest, _ = strings.Cut(rest, "\n")
					writeGateFile(t, dir, ".bddcoverage.ndjson", first+rest)
				}
			}
			if tc.stale {
				writeGateFile(t, dir, rel, strings.ReplaceAll(tc.body, "gone", "missing"))
			}
			static, _, err := reqcoverage.CheckProject(dir, specRequirementsFile)
			if err != nil || !static.Passed() {
				t.Fatalf("all tags and scenario bodies should be present: %v %v", err, static.Findings)
			}
			err = NewValidator(planDoneStatus()).CanStartPhase(status.PhaseV2Build, dir)
			if tc.wantError == "" && err != nil {
				t.Fatalf("bound scenarios must allow BUILD: %v", err)
			}
			if tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Fatalf("want BUILD blocked for %q, got %v", tc.wantError, err)
			}
		})
	}
}

func TestBuildStartChecksCreditedExampleRows(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	writeGateFile(t, dir, specRequirementsFile, gateSpec)
	writeGateFile(t, dir, bddCoverageConfigFile, "features: [features/demo.feature]\n")
	writeGateFile(t, dir, "features/demo.feature", `Feature: Demo
  Scenario Outline: deleting a saved record
    When a user deletes <id>
    Then the record is gone

    @selected @DEMO-01 @DEMO-02
    Examples:
      | id |
      | 1  |

    @DEMO-02
    Examples:
      | id |
      | 2  |

    Examples:
      | id |
      | 3  |
`)
	run := func(tags string) error {
		t.Helper()
		code := coverageEvents(dir, filepath.Join(dir, "features"), tags, func(sc *godog.ScenarioContext) {
			sc.When(`^a user deletes (\d+)$`, func(int) error { return errors.New("deletion not implemented") })
			sc.Then(`^the record is gone$`, func() { t.Error("assertion should be skipped after failure") })
		})
		if code != 1 {
			t.Fatalf("expected a failing implementation, got runner exit %d", code)
		}
		return NewValidator(planDoneStatus()).CanStartPhase(status.PhaseV2Build, dir)
	}
	if err := run("@selected"); err == nil || !strings.Contains(err.Error(), "did not discover case") {
		t.Fatalf("a second tagged row was filtered out: %v", err)
	}
	if err := run("@DEMO-02"); err != nil {
		t.Fatalf("all credited rows were bound, only the untagged row was filtered out: %v", err)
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
	var problem *ValidationError
	if !errors.As(err, &problem) || !strings.Contains(problem.Fix, bddCoverageConfigFile) || strings.Contains(problem.Fix, "remove "+bddCoverageConfigFile) {
		t.Fatalf("expected advice to repair the coverage configuration, got %v", err)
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
