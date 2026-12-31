package steps

import (
	"context"
	"fmt"

	"github.com/cucumber/godog"
)

type observabilityPackageGuardrailStateKey struct{}

// RegisterObservabilityPackageGuardrailSteps verifies that observability
// packages keep executable SPEC traceability.
func RegisterObservabilityPackageGuardrailSteps(ctx *godog.ScenarioContext) {
	cfg := packageSpecGuardrailConfig{
		stateKey:           observabilityPackageGuardrailStateKey{},
		label:              "observability package",
		featurePath:        "agm/test/bdd/features/observability_package_guardrails.feature",
		configuredPattern:  `^observability package "([^"]*)" is configured$`,
		validatePattern:    `^AGM validates observability package coverage$`,
		colocatedPattern:   `^observability package "([^"]*)" should have a co-located SPEC$`,
		requirementPattern: `^observability package SPEC should declare requirement "([^"]*)" containing "([^"]*)"$`,
	}
	registerPackageSpecGuardrailSteps(ctx, cfg)

	check := func(pkg, test string) func(context.Context) error {
		return func(ctx context.Context) error {
			state, err := getPackageSpecGuardrailState(ctx, cfg)
			if err != nil {
				return err
			}
			if state.pkg != pkg {
				return fmt.Errorf("configured package %q, want %q", state.pkg, pkg)
			}
			if out, err := runLocalGuardrailNamedGoTests(ctx, "./"+pkg, test); err != nil {
				return fmt.Errorf("%s: %w\n%s", test, err, out)
			}
			return nil
		}
	}
	ctx.Step(`^missing branch names should count toward neither branch threshold$`, check("pkg/citrend", "TestBrokenRequiresKnownBranches"))
	ctx.Step(`^scheduled failures should still count$`, check("pkg/citrend", "TestBroken"))
	ctx.Step(`^a slowdown should require enough recent and baseline timings$`, check("pkg/citrend", "TestTooFewRunsAreNotEvidence"))
	ctx.Step(`^a cancellation share with missing outcome timings should be unavailable$`, check("pkg/citrend", "TestCancelledTimeNeedsBothSides"))
	ctx.Step(`^the report should be healthy before the third failure and degraded at that instant$`, check("cmd/ci-trend", "TestAsOfReadsNoLaterRun"))
}
