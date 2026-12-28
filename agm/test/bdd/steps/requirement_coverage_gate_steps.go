package steps

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/cucumber/godog"

	"github.com/vbonnet/dear-agent/internal/earsbdd"
	"github.com/vbonnet/dear-agent/internal/reqcoverage"
)

// requirementCoverageSpecFile mirrors the Wayfinder SPEC phase deliverable the
// BUILD-start gate checks.
const requirementCoverageSpecFile = "SPEC-solution-requirements.md"

type requirementCoverageStateKey struct{}

type requirementCoverageState struct {
	dir     string
	report  reqcoverage.Report
	err     error
	checked bool

	// startPhaseOutput and startPhaseErr hold the run of Wayfinder's own
	// start-phase command tests, which drive real BUILD transitions.
	startPhaseOutput string
	startPhaseErr    error
	startPhaseRan    bool

	// elsewhere holds directories outside the project that a scenario made,
	// removed when the scenario ends.
	elsewhere []string
}

// RegisterRequirementCoverageGateSteps registers the per-requirement BDD
// coverage gate steps. Each scenario gets its own temporary project directory.
func RegisterRequirementCoverageGateSteps(ctx *godog.ScenarioContext) {
	ctx.Before(func(ctx context.Context, _ *godog.Scenario) (context.Context, error) {
		return context.WithValue(ctx, requirementCoverageStateKey{}, &requirementCoverageState{}), nil
	})
	ctx.After(func(ctx context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if state, ok := ctx.Value(requirementCoverageStateKey{}).(*requirementCoverageState); ok {
			if state.dir != "" {
				_ = os.RemoveAll(state.dir)
			}
			for _, dir := range state.elsewhere {
				_ = os.RemoveAll(dir)
			}
		}
		return ctx, err
	})
	ctx.Step(`^a coverage project whose SPEC is:$`, createRequirementCoverageProject)
	ctx.Step(`^the coverage project SPEC is replaced with:$`, replaceRequirementCoverageSpec)
	ctx.Step(`^the coverage project SPEC is larger than the read limit$`, oversizeRequirementCoverageSpec)
	ctx.Step(`^the coverage project has feature "([^"]*)":$`, writeRequirementCoverageFeature)
	ctx.Step(`^the coverage project has file "([^"]*)":$`, writeRequirementCoverageFeature)
	ctx.Step(`^the coverage config lists "([^"]*)"$`, writeRequirementCoverageConfigEntry)
	ctx.Step(`^the coverage config is:$`, writeRequirementCoverageConfig)
	ctx.Step(`^the demo feature is generated from the coverage SPEC$`, generateCoverageDemo)
	ctx.Step(`^the strict demo suite records (its events|a failure)$`, recordCoverageDemoRun)
	ctx.Step(`^the strict demo suite records its events through (a link to the project|a copy of the project)$`, recordCoverageDemoRunElsewhere)
	ctx.Step(`^the demo runner evidence is accepted$`, func(ctx context.Context) error { return checkDemoEvidence(ctx, "") })
	ctx.Step(`^the demo runner evidence is rejected for "([^"]*)"$`, checkDemoEvidence)
	ctx.Step(`^with SPEC (required|skipped) the BUILD transition (starts|reports missing DEMO-02|reports missing runner evidence)$`, checkCoverageBuild)
	ctx.Step(`^the coverage config is a dangling link$`, brokenCoverageLink)
	ctx.Step(`^requirement coverage is checked$`, checkRequirementCoverage)
	ctx.Step(`^requirement coverage passes$`, requirementCoveragePasses)
	ctx.Step(`^requirement coverage is not configured$`, requirementCoverageNotConfigured)
	ctx.Step(`^requirement coverage reports a "([^"]*)" finding for "([^"]*)"$`, requirementCoverageReportsFindingFor)
	ctx.Step(`^requirement coverage reports a "([^"]*)" finding$`, requirementCoverageReportsFinding)
	ctx.Step(`^requirement coverage reports (\d+) findings?$`, requirementCoverageReportsCount)
	ctx.Step(`^the requirement coverage check fails with "([^"]*)"$`, requirementCoverageFailsWith)
	ctx.Step(`^Wayfinder's start-phase command runs the BUILD coverage gate cases$`, runStartPhaseCoverageCases)
	ctx.Step(`^the start-phase case "([^"]*)" passes$`, startPhaseCoverageCasePasses)
}

func requirementCoverage(ctx context.Context) (*requirementCoverageState, error) {
	state, ok := ctx.Value(requirementCoverageStateKey{}).(*requirementCoverageState)
	if !ok || state == nil {
		return nil, errors.New("requirement coverage state is not initialized")
	}
	if state.dir == "" {
		dir, err := os.MkdirTemp("", "reqcoverage-bdd-")
		if err != nil {
			return nil, err
		}
		state.dir = dir
	}
	return state, nil
}

func writeRequirementCoverageFile(ctx context.Context, rel, body string) error {
	state, err := requirementCoverage(ctx)
	if err != nil {
		return err
	}
	path := filepath.Join(state.dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(body+"\n"), 0o600)
}

func createRequirementCoverageProject(ctx context.Context, spec *godog.DocString) error {
	return writeRequirementCoverageFile(ctx, requirementCoverageSpecFile, spec.Content)
}

func replaceRequirementCoverageSpec(ctx context.Context, spec *godog.DocString) error {
	return writeRequirementCoverageFile(ctx, requirementCoverageSpecFile, spec.Content)
}

func oversizeRequirementCoverageSpec(ctx context.Context) error {
	line := "**DEMO-01** When a user saves, the system shall persist the record.\n"
	return writeRequirementCoverageFile(ctx, requirementCoverageSpecFile, strings.Repeat(line, (1<<20)/len(line)+1))
}

func writeRequirementCoverageFeature(ctx context.Context, rel string, body *godog.DocString) error {
	return writeRequirementCoverageFile(ctx, rel, body.Content)
}

func writeRequirementCoverageConfigEntry(ctx context.Context, entry string) error {
	return writeRequirementCoverageFile(ctx, reqcoverage.ConfigFile, fmt.Sprintf("features:\n  - %q", entry))
}

func writeRequirementCoverageConfig(ctx context.Context, body *godog.DocString) error {
	return writeRequirementCoverageFile(ctx, reqcoverage.ConfigFile, body.Content)
}

func brokenCoverageLink(ctx context.Context) error {
	state, err := requirementCoverage(ctx)
	if err != nil {
		return err
	}
	return os.Symlink("missing.yml", filepath.Join(state.dir, reqcoverage.ConfigFile))
}

func generateCoverageDemo(ctx context.Context) error {
	state, err := requirementCoverage(ctx)
	if err != nil {
		return err
	}
	spec := filepath.Join(state.dir, requirementCoverageSpecFile)
	reqs, err := earsbdd.ExtractFile(spec)
	if err != nil {
		return err
	}
	return writeRequirementCoverageFile(ctx, "bdd/demo.feature", earsbdd.Generate(spec, reqs).Content)
}

func checkDemoEvidence(ctx context.Context, want string) error {
	state, err := requirementCoverage(ctx)
	if err != nil {
		return err
	}
	report, _, err := reqcoverage.CheckProject(state.dir, requirementCoverageSpecFile)
	if err != nil {
		return err
	}
	if !report.Passed() {
		return fmt.Errorf("expected a complete static trace, got %v", report.Findings)
	}
	err = report.VerifyRunner(state.dir)
	if want == "" {
		return err
	}
	if err == nil {
		return fmt.Errorf("expected runner rejection for %q, but verification passed", want)
	}
	if !strings.Contains(err.Error(), want) {
		return fmt.Errorf("expected runner rejection for %q: %w", want, err)
	}
	return nil
}

func recordCoverageDemoRun(ctx context.Context, outcome string) error {
	state, err := requirementCoverage(ctx)
	if err != nil {
		return err
	}
	want := 0
	if outcome == "a failure" {
		want = 1
	}
	return runCoverageDemoSuite(state, filepath.Join(state.dir, "bdd"), want)
}

// recordCoverageDemoRunElsewhere runs the demo suite on the project's features
// through a symlink to the project, or on a copy of them in another directory.
// The link names the same files by another path; the copy is a different file.
func recordCoverageDemoRunElsewhere(ctx context.Context, how string) error {
	state, err := requirementCoverage(ctx)
	if err != nil {
		return err
	}
	other, err := os.MkdirTemp("", "reqcoverage-elsewhere-")
	if err != nil {
		return err
	}
	// Keep the link until the scenario ends: the gate resolves it later.
	state.elsewhere = append(state.elsewhere, other)
	root := filepath.Join(other, "project")
	if how == "a link to the project" {
		if err := os.Symlink(state.dir, root); err != nil {
			return fmt.Errorf("link project: %w", err)
		}
	} else if err := copyDir(filepath.Join(state.dir, "bdd"), filepath.Join(root, "bdd")); err != nil {
		return err
	}
	return runCoverageDemoSuite(state, filepath.Join(root, "bdd"), 0)
}

func copyDir(from, to string) error {
	return filepath.WalkDir(from, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
}

func runCoverageDemoSuite(state *requirementCoverageState, featureDir string, want int) error {
	suite := godog.TestSuite{
		Options: &godog.Options{
			Strict: true,
			Paths:  []string{featureDir},
			Format: "events:" + filepath.Join(state.dir, ".bddcoverage.ndjson"),
		},
		ScenarioInitializer: func(sc *godog.ScenarioContext) {
			records := map[int]bool{1: true}
			sc.When(`^a user saves$`, func() { records[2] = true })
			sc.Then(`^the record is persisted$`, func() error {
				if !records[2] {
					return errors.New("record was not saved")
				}
				return nil
			})
			sc.When(`^a user deletes (\d+)$`, func(id int) { delete(records, id) })
			sc.Then(`^the record is removed$`, func() error {
				if records[1] {
					return errors.New("record was not removed")
				}
				return nil
			})
		},
	}
	if code := suite.Run(); code != want {
		return fmt.Errorf("demo suite exited with %d, expected %d", code, want)
	}
	return nil
}

// The Wayfinder validator is internal to the session command. Exercise the
// public CLI in this same fixture and verify the resulting session state.
func checkCoverageBuild(ctx context.Context, profile, expected string) error {
	state, err := requirementCoverage(ctx)
	if err != nil {
		return err
	}
	var status strings.Builder
	status.WriteString(`---
schema_version: "2.0"
project_name: coverage-bdd
project_type: feature
risk_level: M
current_waypoint: SETUP
status: in-progress
created_at: 2026-01-01T00:00:00Z
updated_at: 2026-01-01T00:10:00Z
waypoint_history:
`)
	phases := []string{"CHARTER", "PROBLEM", "RESEARCH"}
	if profile == "required" {
		phases = append(phases, "DESIGN", "SPEC", "PLAN")
	}
	for i, phase := range append(phases, "SETUP") {
		fmt.Fprintf(&status, `  - name: %s
    status: completed
    started_at: 2026-01-01T00:%02d:00Z
    completed_at: 2026-01-01T00:%02d:00Z
`, phase, i, i+1)
	}
	if profile == "skipped" {
		status.WriteString("skip_phases: [DESIGN, SPEC, PLAN]\n")
	}
	const marker = "WAYFINDER-STATUS.md"
	status.WriteString("---")
	if err := writeRequirementCoverageFile(ctx, marker, status.String()); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	bin := filepath.Join(state.dir, "wayfinder")
	build := exec.CommandContext(ctx, "go", "build", "-o", bin, "./wayfinder/cmd/wayfinder")
	build.Dir = packageSpecBDDRepoRoot()
	if output, err := build.CombinedOutput(); err != nil {
		return fmt.Errorf("build wayfinder: %w: %s", err, output)
	}
	cmd := exec.CommandContext(ctx, bin, "session", "start-phase", "BUILD", "--allow-dirty")
	cmd.Dir = state.dir
	cmd.Env = []string{"HOME=" + state.dir, "PATH=" + state.dir, "ENGRAM_TEST_MODE=1", "ENGRAM_TEST_WORKSPACE=test"}
	output, runErr := cmd.CombinedOutput()
	got, err := os.ReadFile(filepath.Join(state.dir, marker))
	if err != nil {
		return err
	}
	if expected == "starts" {
		if runErr != nil {
			return fmt.Errorf("start BUILD: %w: %s", runErr, output)
		}
		if !strings.Contains(string(got), "current_waypoint: BUILD") {
			return fmt.Errorf("BUILD start did not advance the saved waypoint: %s", got)
		}
	} else {
		reason := "DEMO-02"
		if expected == "reports missing runner evidence" {
			reason = ".bddcoverage.ndjson"
		}
		if runErr == nil || !strings.Contains(string(output), reason) || !strings.Contains(string(got), "current_waypoint: SETUP") {
			return fmt.Errorf("expected a rejection naming %s with SETUP unchanged, got %s and status %s", reason, output, got)
		}
	}
	return nil
}

func checkRequirementCoverage(ctx context.Context) error {
	state, err := requirementCoverage(ctx)
	if err != nil {
		return err
	}
	state.report, _, state.err = reqcoverage.CheckProject(state.dir, requirementCoverageSpecFile)
	state.checked = true
	return nil
}

func checkedRequirementCoverage(ctx context.Context) (*requirementCoverageState, error) {
	state, err := requirementCoverage(ctx)
	if err != nil {
		return nil, err
	}
	if !state.checked {
		return nil, errors.New("requirement coverage was not checked")
	}
	return state, nil
}

func requirementCoveragePasses(ctx context.Context) error {
	state, err := checkedRequirementCoverage(ctx)
	if err != nil {
		return err
	}
	if state.err != nil {
		return fmt.Errorf("expected coverage to pass, got error: %w", state.err)
	}
	if !state.report.Passed() {
		return fmt.Errorf("expected coverage to pass, got findings: %v", state.report.Findings)
	}
	return nil
}

func requirementCoverageNotConfigured(ctx context.Context) error {
	state, err := checkedRequirementCoverage(ctx)
	if err != nil {
		return err
	}
	if state.err == nil {
		return errors.New("expected coverage to be not configured, got no error")
	}
	if !errors.Is(state.err, reqcoverage.ErrNotConfigured) {
		return fmt.Errorf("expected coverage to be not configured, got %w", state.err)
	}
	return nil
}

func requirementCoverageFindings(ctx context.Context) ([]reqcoverage.Finding, error) {
	state, err := checkedRequirementCoverage(ctx)
	if err != nil {
		return nil, err
	}
	if state.err != nil {
		return nil, fmt.Errorf("expected coverage findings, got error: %w", state.err)
	}
	return state.report.Findings, nil
}

func requirementCoverageReportsFindingFor(ctx context.Context, kind, id string) error {
	findings, err := requirementCoverageFindings(ctx)
	if err != nil {
		return err
	}
	for _, f := range findings {
		if string(f.Kind) == kind && f.ID == id {
			return nil
		}
	}
	return fmt.Errorf("expected a %s finding for %s, got %v", kind, id, findings)
}

func requirementCoverageReportsFinding(ctx context.Context, kind string) error {
	findings, err := requirementCoverageFindings(ctx)
	if err != nil {
		return err
	}
	for _, f := range findings {
		if string(f.Kind) == kind {
			return nil
		}
	}
	return fmt.Errorf("expected a %s finding, got %v", kind, findings)
}

func requirementCoverageReportsCount(ctx context.Context, want int) error {
	findings, err := requirementCoverageFindings(ctx)
	if err != nil {
		return err
	}
	if len(findings) != want {
		return fmt.Errorf("expected %d finding(s), got %d: %v", want, len(findings), findings)
	}
	return nil
}

func requirementCoverageFailsWith(ctx context.Context, text string) error {
	state, err := checkedRequirementCoverage(ctx)
	if err != nil {
		return err
	}
	if state.err == nil {
		return fmt.Errorf("expected the check to fail with %q, got no error", text)
	}
	if errors.Is(state.err, reqcoverage.ErrNotConfigured) {
		return fmt.Errorf("expected the check to fail with %q, got %w", text, state.err)
	}
	if !strings.Contains(state.err.Error(), text) {
		return fmt.Errorf("expected error containing %q, got %w", text, state.err)
	}
	return nil
}

// startPhaseCoverageTest is the Wayfinder command test that starts BUILD
// through the real start-phase command for each coverage gate case. The
// validator lives in an internal package this suite cannot import, so the
// scenario runs that test and checks each named case.
const startPhaseCoverageTest = "TestStartBuildCoverageGate"

func runStartPhaseCoverageCases(ctx context.Context) error {
	state, ok := ctx.Value(requirementCoverageStateKey{}).(*requirementCoverageState)
	if !ok {
		return errors.New("requirement coverage state missing")
	}
	// Allow for a cold build of the command package on a busy runner.
	testCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(testCtx, "go", "test", "./wayfinder/cmd/wayfinder-session/commands",
		"-run", "^"+startPhaseCoverageTest+"$", "-count=1", "-v")
	cmd.Dir = packageSpecBDDRepoRoot()
	output, err := cmd.CombinedOutput()
	if testCtx.Err() != nil {
		return fmt.Errorf("start-phase coverage cases timed out: %w", testCtx.Err())
	}
	state.startPhaseOutput, state.startPhaseErr, state.startPhaseRan = string(output), err, true
	return nil
}

func startPhaseCoverageCasePasses(ctx context.Context, name string) error {
	state, ok := ctx.Value(requirementCoverageStateKey{}).(*requirementCoverageState)
	if !ok || !state.startPhaseRan {
		return errors.New("the start-phase coverage cases have not run")
	}
	if state.startPhaseErr != nil {
		return fmt.Errorf("start-phase coverage cases failed: %w\n%s", state.startPhaseErr, state.startPhaseOutput)
	}
	want := "--- PASS: " + startPhaseCoverageTest + "/" + strings.ReplaceAll(name, " ", "_") + " "
	if !strings.Contains(state.startPhaseOutput, want) {
		return fmt.Errorf("start-phase case %q did not pass; output:\n%s", name, state.startPhaseOutput)
	}
	return nil
}
