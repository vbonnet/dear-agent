package steps

import (
	"context"
	"fmt"

	"github.com/cucumber/godog"
)

type safePushPolicyState struct {
	argumentsOutput string
	argumentsErr    error
	forceOutput     string
	forceErr        error
}

type safePushPolicyStateKey struct{}

// RegisterSafePushForcePolicySteps binds the safe-push feature to the
// executable cmd/safe-push regressions.
func RegisterSafePushForcePolicySteps(ctx *godog.ScenarioContext) {
	ctx.Before(func(ctx context.Context, _ *godog.Scenario) (context.Context, error) {
		return context.WithValue(ctx, safePushPolicyStateKey{}, &safePushPolicyState{}), nil
	})
	ctx.Step(`^AGM runs the safe-push argument regressions$`, agmRunsSafePushArgumentRegressions)
	ctx.Step(`^help should succeed and malformed repository or timeout arguments should be rejected$`, safePushArgumentsShouldHold)
	ctx.Step(`^AGM runs the safe-push force-push regressions$`, agmRunsSafePushForceRegressions)
	ctx.Step(`^a force-push to a protected branch should be refused and one to an unprotected branch allowed$`, safePushForcePolicyShouldHold)
}

func getSafePushPolicyState(ctx context.Context) (*safePushPolicyState, error) {
	state, ok := ctx.Value(safePushPolicyStateKey{}).(*safePushPolicyState)
	if !ok || state == nil {
		return nil, fmt.Errorf("safe-push scenario state is not initialized")
	}
	return state, nil
}

func agmRunsSafePushArgumentRegressions(ctx context.Context) error {
	state, err := getSafePushPolicyState(ctx)
	if err != nil {
		return err
	}
	state.argumentsOutput, state.argumentsErr = runLocalGuardrailNamedGoTests(ctx,
		"./cmd/safe-push",
		"TestRun_Help",
		"TestRun_MissingCArg",
		"TestRun_MissingTimeoutArg",
		"TestRun_InvalidTimeout",
		"TestUsageContainsBinaryName",
	)
	return nil
}

func safePushArgumentsShouldHold(ctx context.Context) error {
	state, err := getSafePushPolicyState(ctx)
	if err != nil {
		return err
	}
	if state.argumentsErr != nil {
		return fmt.Errorf("safe-push argument regressions: %w: %s", state.argumentsErr, state.argumentsOutput)
	}
	return nil
}

func agmRunsSafePushForceRegressions(ctx context.Context) error {
	state, err := getSafePushPolicyState(ctx)
	if err != nil {
		return err
	}
	state.forceOutput, state.forceErr = runLocalGuardrailNamedGoTests(ctx,
		"./cmd/safe-push",
		"TestRun_RejectsProtectedForcePush",
		"TestRun_CheckAllowsForceWithLeaseForNonProtectedBranch",
	)
	return nil
}

func safePushForcePolicyShouldHold(ctx context.Context) error {
	state, err := getSafePushPolicyState(ctx)
	if err != nil {
		return err
	}
	if state.forceErr != nil {
		return fmt.Errorf("safe-push force-push regressions: %w: %s", state.forceErr, state.forceOutput)
	}
	return nil
}
