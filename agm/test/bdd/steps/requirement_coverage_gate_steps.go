package steps

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/cucumber/godog"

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
}

// RegisterRequirementCoverageGateSteps registers the per-requirement BDD
// coverage gate steps. Each scenario gets its own temporary project directory.
func RegisterRequirementCoverageGateSteps(ctx *godog.ScenarioContext) {
	ctx.Before(func(ctx context.Context, _ *godog.Scenario) (context.Context, error) {
		return context.WithValue(ctx, requirementCoverageStateKey{}, &requirementCoverageState{}), nil
	})
	ctx.After(func(ctx context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if state, ok := ctx.Value(requirementCoverageStateKey{}).(*requirementCoverageState); ok && state.dir != "" {
			_ = os.RemoveAll(state.dir)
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
	ctx.Step(`^requirement coverage is checked$`, checkRequirementCoverage)
	ctx.Step(`^requirement coverage passes$`, requirementCoveragePasses)
	ctx.Step(`^requirement coverage is not configured$`, requirementCoverageNotConfigured)
	ctx.Step(`^requirement coverage reports a "([^"]*)" finding for "([^"]*)"$`, requirementCoverageReportsFindingFor)
	ctx.Step(`^requirement coverage reports a "([^"]*)" finding$`, requirementCoverageReportsFinding)
	ctx.Step(`^requirement coverage reports (\d+) findings?$`, requirementCoverageReportsCount)
	ctx.Step(`^the requirement coverage check fails with "([^"]*)"$`, requirementCoverageFailsWith)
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
