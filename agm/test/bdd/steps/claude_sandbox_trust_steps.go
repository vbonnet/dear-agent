package steps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/cucumber/godog"

	"github.com/vbonnet/dear-agent/agm/internal/claudetrust"
)

type claudeSandboxTrustStateKey struct{}

type claudeSandboxTrustState struct {
	home       string
	config     string
	sandbox    string
	workDir    string
	outside    string
	before     []byte
	requestErr error
}

// RegisterClaudeSandboxTrustSteps registers production-backed steps for AGM's
// exact-path Claude Code sandbox trust.
func RegisterClaudeSandboxTrustSteps(ctx *godog.ScenarioContext) {
	ctx.Before(func(ctx context.Context, _ *godog.Scenario) (context.Context, error) {
		home, err := os.MkdirTemp("", "agm-bdd-claude-trust-*")
		if err != nil {
			return ctx, err
		}
		// macOS temp directories sit behind a symlink; Claude Code keys the
		// resolved path, so the steps compare against that.
		if home, err = filepath.EvalSymlinks(home); err != nil {
			return ctx, err
		}
		config := filepath.Join(home, ".claude.json")
		if err := os.WriteFile(config, []byte(`{"numStartups": 3, "projects": {}}`+"\n"), 0o600); err != nil {
			return ctx, err
		}
		return context.WithValue(ctx, claudeSandboxTrustStateKey{}, &claudeSandboxTrustState{home: home, config: config}), nil
	})
	ctx.After(func(ctx context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if state, ok := ctx.Value(claudeSandboxTrustStateKey{}).(*claudeSandboxTrustState); ok {
			_ = os.RemoveAll(state.home)
		}
		return ctx, err
	})
	ctx.Step(`^an AGM sandbox whose repository declares MCP server "([^"]*)"$`, claudeTrustSandboxWithMCP)
	ctx.Step(`^an AGM sandbox laid out like macOS, whose working directory is reached through a symlink$`, claudeTrustSymlinkedSandbox)
	ctx.Step(`^Claude Code should trust exactly the symlink-resolved working directory$`, claudeTrustExactlyResolvedWorkDir)
	ctx.Step(`^AGM records Claude Code trust for the sandbox working directory$`, claudeTrustRecordSandbox)
	ctx.Step(`^AGM recorded Claude Code trust for the sandbox working directory$`, claudeTrustRecordSandboxMustSucceed)
	ctx.Step(`^Claude Code should trust exactly the sandbox working directory$`, claudeTrustExactlyWorkDir)
	ctx.Step(`^no parent directory should be trusted$`, claudeTrustNoParent)
	ctx.Step(`^MCP server "([^"]*)" should be declined for the sandbox$`, claudeTrustMCPDeclined)
	ctx.Step(`^a directory that is not an AGM sandbox$`, claudeTrustOutsideDir)
	ctx.Step(`^AGM records Claude Code trust for that directory$`, claudeTrustRecordOutside)
	ctx.Step(`^the trust request should be refused$`, claudeTrustRefused)
	ctx.Step(`^Claude Code's config should be unchanged$`, claudeTrustConfigUnchanged)
	ctx.Step(`^the sandbox is reaped$`, claudeTrustReap)
	ctx.Step(`^Claude Code should trust nothing inside the sandbox$`, claudeTrustNothingInside)
}

func claudeTrustState(ctx context.Context) (*claudeSandboxTrustState, error) {
	state, ok := ctx.Value(claudeSandboxTrustStateKey{}).(*claudeSandboxTrustState)
	if !ok {
		return nil, errors.New("claude sandbox trust state missing")
	}
	return state, nil
}

func claudeTrustSandboxWithMCP(ctx context.Context, server string) error {
	state, err := claudeTrustState(ctx)
	if err != nil {
		return err
	}
	state.sandbox = filepath.Join(state.home, ".agm", "sandboxes", "bdd-sandbox")
	state.workDir = filepath.Join(state.sandbox, "merged")
	if err := os.MkdirAll(state.workDir, 0o700); err != nil {
		return err
	}
	mcp := fmt.Sprintf(`{"mcpServers": {%q: {"command": "repo-tool"}}}`, server)
	return os.WriteFile(filepath.Join(state.workDir, ".mcp.json"), []byte(mcp), 0o600)
}

// claudeTrustSymlinkedSandbox mirrors internal/sandbox/apfs: "merged" is a
// symlink to "upper" and the session starts in merged/repo0.
func claudeTrustSymlinkedSandbox(ctx context.Context) error {
	state, err := claudeTrustState(ctx)
	if err != nil {
		return err
	}
	state.sandbox = filepath.Join(state.home, ".agm", "sandboxes", "bdd-sandbox")
	state.workDir = filepath.Join(state.sandbox, "merged", "repo0")
	upper := filepath.Join(state.sandbox, "upper")
	if err := os.MkdirAll(filepath.Join(upper, "repo0"), 0o700); err != nil {
		return err
	}
	return os.Symlink(upper, filepath.Join(state.sandbox, "merged"))
}

func claudeTrustExactlyResolvedWorkDir(ctx context.Context) error {
	state, err := claudeTrustState(ctx)
	if err != nil {
		return err
	}
	if state.requestErr != nil {
		return state.requestErr
	}
	entry, err := claudeTrustProjectEntry(state.config, filepath.Join(state.sandbox, "upper", "repo0"))
	if err != nil {
		return err
	}
	if entry["hasTrustDialogAccepted"] != true {
		return fmt.Errorf("resolved working directory is not trusted: %v", entry)
	}
	if entry, err = claudeTrustProjectEntry(state.config, state.workDir); err != nil {
		return err
	}
	if entry != nil {
		return fmt.Errorf("trust was also recorded for the symlink path %q", state.workDir)
	}
	return nil
}

func claudeTrustRecordSandbox(ctx context.Context) error {
	state, err := claudeTrustState(ctx)
	if err != nil {
		return err
	}
	state.requestErr = claudetrust.TrustSandbox(state.config, state.sandbox, state.workDir)
	return nil
}

func claudeTrustRecordSandboxMustSucceed(ctx context.Context) error {
	state, err := claudeTrustState(ctx)
	if err != nil {
		return err
	}
	return claudetrust.TrustSandbox(state.config, state.sandbox, state.workDir)
}

func claudeTrustExactlyWorkDir(ctx context.Context) error {
	state, err := claudeTrustState(ctx)
	if err != nil {
		return err
	}
	if state.requestErr != nil {
		return state.requestErr
	}
	trusted, err := claudetrust.IsTrusted(state.config, state.workDir)
	if err != nil {
		return err
	}
	if !trusted {
		return fmt.Errorf("sandbox working directory %q is not trusted", state.workDir)
	}
	return nil
}

func claudeTrustNoParent(ctx context.Context) error {
	state, err := claudeTrustState(ctx)
	if err != nil {
		return err
	}
	for dir := filepath.Dir(state.workDir); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		trusted, err := claudetrust.IsTrusted(state.config, dir)
		if err != nil {
			return err
		}
		if trusted {
			return fmt.Errorf("parent %q was trusted", dir)
		}
	}
	return nil
}

func claudeTrustMCPDeclined(ctx context.Context, server string) error {
	state, err := claudeTrustState(ctx)
	if err != nil {
		return err
	}
	entry, err := claudeTrustProjectEntry(state.config, state.workDir)
	if err != nil {
		return err
	}
	declined, _ := entry["disabledMcpjsonServers"].([]any)
	for _, name := range declined {
		if name == server {
			return nil
		}
	}
	return fmt.Errorf("MCP server %q not declined: %v", server, entry["disabledMcpjsonServers"])
}

func claudeTrustOutsideDir(ctx context.Context) error {
	state, err := claudeTrustState(ctx)
	if err != nil {
		return err
	}
	state.sandbox = filepath.Join(state.home, ".agm", "sandboxes", "bdd-sandbox")
	if err := os.MkdirAll(state.sandbox, 0o700); err != nil {
		return err
	}
	state.outside = filepath.Join(state.home, "projects", "repo")
	if err := os.MkdirAll(state.outside, 0o700); err != nil {
		return err
	}
	state.before, err = os.ReadFile(state.config)
	return err
}

func claudeTrustRecordOutside(ctx context.Context) error {
	state, err := claudeTrustState(ctx)
	if err != nil {
		return err
	}
	state.requestErr = claudetrust.TrustSandbox(state.config, state.sandbox, state.outside)
	return nil
}

func claudeTrustRefused(ctx context.Context) error {
	state, err := claudeTrustState(ctx)
	if err != nil {
		return err
	}
	if state.requestErr == nil {
		return errors.New("trust outside an AGM sandbox was accepted")
	}
	return nil
}

func claudeTrustConfigUnchanged(ctx context.Context) error {
	state, err := claudeTrustState(ctx)
	if err != nil {
		return err
	}
	after, err := os.ReadFile(state.config)
	if err != nil {
		return err
	}
	if string(after) != string(state.before) {
		return fmt.Errorf("config changed:\n%s", after)
	}
	return nil
}

func claudeTrustReap(ctx context.Context) error {
	state, err := claudeTrustState(ctx)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(state.sandbox); err != nil {
		return err
	}
	return claudetrust.ForgetSandbox(state.config, state.sandbox)
}

func claudeTrustNothingInside(ctx context.Context) error {
	state, err := claudeTrustState(ctx)
	if err != nil {
		return err
	}
	entry, err := claudeTrustProjectEntry(state.config, state.workDir)
	if err != nil {
		return err
	}
	if entry != nil {
		return fmt.Errorf("sandbox entry still present: %v", entry)
	}
	return nil
}

func claudeTrustProjectEntry(config, dir string) (map[string]any, error) {
	data, err := os.ReadFile(config)
	if err != nil {
		return nil, err
	}
	var document struct {
		Projects map[string]map[string]any `json:"projects"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	return document.Projects[dir], nil
}
