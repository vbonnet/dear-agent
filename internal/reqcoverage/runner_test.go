package reqcoverage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cucumber/godog"
)

// Run the same feature glob as the project. Only one of the two configured
// files contributes a requirement tag, so a focused run can omit the other.
func runnerProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Chdir(dir)
	write(t, dir, "SPEC.md", twoReqSpec)
	write(t, dir, ConfigFile, "features: [bdd/*.feature]\n")
	write(t, dir, "bdd/save.feature", `Feature: Records
  @DEMO-01 @DEMO-02
  Scenario: Save and delete
    Given a saved record
    When a user deletes the record
    Then the record is gone
`)
	write(t, dir, "bdd/other.feature", "Feature: Other\n  Scenario: Unrelated\n    Then another subsystem runs\n")
	return dir
}

func runFilteredSuite(t *testing.T, path, tags string) string {
	t.Helper()
	const events = ".bddcoverage.ndjson"
	suite := godog.TestSuite{
		Options: &godog.Options{Paths: []string{path}, Tags: tags, Strict: true, Format: "events:" + events},
		ScenarioInitializer: func(sc *godog.ScenarioContext) {
			path := filepath.Join(t.TempDir(), "record")
			sc.Given(`^a saved record$`, func() error {
				return os.WriteFile(path, []byte("saved"), 0o600)
			})
			sc.When(`^a user deletes the record$`, func() error { return os.Remove(path) })
			sc.Then(`^the record is gone$`, func() error {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					return errors.New("expected a missing record")
				}
				return nil
			})
		},
	}
	if code := suite.Run(); code != 0 {
		t.Fatalf("strict suite exited with %d", code)
	}
	data, err := os.ReadFile(events)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestVerifyRunnerResolvesProjectAndFeaturePaths(t *testing.T) {
	dir := runnerProject(t)
	for _, suitePath := range []string{filepath.Join(dir, "bdd"), filepath.Join(dir, "bdd", "save.feature")} {
		events := runFilteredSuite(t, suitePath, "@DEMO-01")
		if strings.Contains(events, "other.feature") || !strings.Contains(events, "save.feature") {
			t.Fatal("filter should select only the file that contributes coverage")
		}
		direct, err := Check("SPEC.md", []string{"bdd/save.feature"})
		if err != nil {
			t.Fatal(err)
		}
		if err := direct.VerifyRunner(dir); err != nil {
			t.Errorf("relative feature with suite %q: %v", suitePath, err)
		}
		for _, configDir := range []string{dir, "."} {
			report, features, err := CheckProject(configDir, "SPEC.md")
			if err != nil || !report.Passed() || len(features) != 2 {
				t.Fatalf("expected both configured files, got %v, %v, %v", features, report.Findings, err)
			}
			for _, evidenceDir := range []string{dir, "."} {
				if err := report.VerifyRunner(evidenceDir); err != nil {
					t.Errorf("suite %q, project %q, evidence %q: %v", suitePath, configDir, evidenceDir, err)
				}
			}
		}
	}
}

func TestVerifyRunnerRequiresOneCompleteRun(t *testing.T) {
	dir := runnerProject(t)
	report, _, err := CheckProject(dir, "SPEC.md")
	if err != nil || !report.Passed() {
		t.Fatalf("static trace: %v %v", report.Findings, err)
	}
	empty := runFilteredSuite(t, filepath.Join(dir, "bdd"), "@NO-MATCH")
	valid := runFilteredSuite(t, filepath.Join(dir, "bdd"), "@DEMO-01")
	if strings.Contains(empty, "TestCaseStarted") || !strings.Contains(empty, "TestRunFinished") {
		t.Fatal("expected a complete run with zero scenarios")
	}
	if err := (Report{}).VerifyRunner(dir); err == nil {
		t.Fatal("an empty report accepted a real run")
	}
	header, _, _ := strings.Cut(valid, "\n")
	for _, tc := range []struct{ name, data string }{
		{name: "no events", data: ""},
		{name: "zero scenarios", data: empty},
		{name: "second start", data: header + "\n" + valid},
		{name: "concatenated runs", data: valid + valid},
		{name: "extra object", data: valid + "{}"},
		{name: "malformed suffix", data: valid + "{"},
		{name: "oversized stream", data: valid + strings.Repeat(" ", 1<<20)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, ".bddcoverage.ndjson", tc.data)
			if err := report.VerifyRunner(dir); err == nil {
				t.Fatal("accepted invalid runner evidence")
			}
		})
	}
	write(t, dir, ".bddcoverage.ndjson", valid)
	if err := report.VerifyRunner(dir); err != nil {
		t.Fatalf("a complete run must still verify against the same report: %v", err)
	}
}

// macOS temp directories live under /var, a link to /private/var, so the
// runner and the gate can name the same file by different paths.
func TestVerifyRunnerMatchesPathsThroughSymlinks(t *testing.T) {
	dir := runnerProject(t)
	link := filepath.Join(t.TempDir(), "project-link")
	if err := os.Symlink(dir, link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	runFilteredSuite(t, filepath.Join(link, "bdd"), "@DEMO-01")
	for _, projectDir := range []string{dir, link} {
		report, _, err := CheckProject(projectDir, "SPEC.md")
		if err != nil || !report.Passed() {
			t.Fatalf("static trace via %s: %v %v", projectDir, report.Findings, err)
		}
		for _, evidenceDir := range []string{dir, link} {
			if err := report.VerifyRunner(evidenceDir); err != nil {
				t.Errorf("project %s, evidence %s: %v", projectDir, evidenceDir, err)
			}
		}
	}
}

func TestVerifyRunnerRejectsRelativeLocationsFromAnotherProject(t *testing.T) {
	original := runnerProject(t)
	report, _, err := CheckProject(original, "SPEC.md")
	if err != nil || !report.Passed() {
		t.Fatalf("static trace: %v %v", report.Findings, err)
	}

	// Run from a different project with identical contents and layout.
	// Godog records no working directory for a relative discovery path.
	runnerProject(t)
	events := runFilteredSuite(t, "bdd", "@DEMO-01")
	write(t, original, ".bddcoverage.ndjson", events)
	if err := report.VerifyRunner(original); err == nil {
		t.Fatal("credited another project's relative event stream")
	}
}
