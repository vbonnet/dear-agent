package steps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/cucumber/godog"

	"github.com/vbonnet/dear-agent/agm/internal/permissionparity/agygate"
)

type agyPermissionGateStateKey struct{}

type agyPermissionGateState struct {
	mode   string
	allow  []string
	exit   int
	stderr string
}

// RegisterAgyPermissionGateSteps registers steps that drive AGM's real AGY
// PreToolUse hook entrypoint against a policy written the way the AGY
// launcher writes it.
func RegisterAgyPermissionGateSteps(ctx *godog.ScenarioContext) {
	ctx.Before(func(ctx context.Context, _ *godog.Scenario) (context.Context, error) {
		return context.WithValue(ctx, agyPermissionGateStateKey{}, &agyPermissionGateState{}), nil
	})
	ctx.Step(`^AGY launched by AGM in permission mode "([^"]*)" with policy "([^"]*)"$`, agyGatePolicy)
	ctx.Step(`^AGY requests tool "([^"]*)" with input "([^"]*)"$`, agyRequestsTool)
	ctx.Step(`^the AGM gate should "([^"]*)" the AGY tool call$`, agyGateShould)
}

func agyGateState(ctx context.Context) (*agyPermissionGateState, error) {
	state, ok := ctx.Value(agyPermissionGateStateKey{}).(*agyPermissionGateState)
	if !ok {
		return nil, errors.New("agy permission gate state missing")
	}
	return state, nil
}

func agyGatePolicy(ctx context.Context, mode, policy string) error {
	state, err := agyGateState(ctx)
	if err != nil {
		return err
	}
	state.mode = mode
	state.allow = nil
	if policy != "" {
		state.allow = []string{policy}
	}
	return nil
}

func agyRequestsTool(ctx context.Context, tool, input string) error {
	state, err := agyGateState(ctx)
	if err != nil {
		return err
	}
	root, err := os.MkdirTemp("", "agm-bdd-agy-gate-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(root) }()
	const session = "bdd-agy-gate"
	if _, err := agygate.EnsurePolicy(root, session, state.mode, state.allow); err != nil {
		return err
	}
	key := "file_path"
	if tool == "run_shell_command" {
		key = "command"
	}
	payload, err := json.Marshal(map[string]any{"tool_name": tool, "tool_input": map[string]any{key: input}})
	if err != nil {
		return err
	}
	env := map[string]string{"AGM_SESSION_NAME": session, "AGM_AGY_GATE_ROOT": root}
	var stdout, stderr strings.Builder
	state.exit = agygate.RunHook(strings.NewReader(string(payload)), &stdout, &stderr, func(key string) string { return env[key] })
	state.stderr = stderr.String()
	return nil
}

func agyGateShould(ctx context.Context, want string) error {
	state, err := agyGateState(ctx)
	if err != nil {
		return err
	}
	got := "allow"
	if state.exit != 0 {
		got = "deny"
	}
	if got != want {
		return fmt.Errorf("agy gate decision = %q (exit %d), want %q: %s", got, state.exit, want, state.stderr)
	}
	return nil
}
