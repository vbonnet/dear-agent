package modelrouter_test

import (
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/agent"
	"github.com/vbonnet/dear-agent/agm/internal/modelrouter"
)

// Update this denylist from https://learn.chatgpt.com/docs/models when
// Codex retires models for ChatGPT sign-in. Explicit historical IDs may stay.
func TestCodexDefaultsAvoidRetiredModels(t *testing.T) {
	retired := map[string]bool{
		"gpt-5.3-codex-spark": true,
		"gpt-5.4":             true,
		"gpt-5.4-mini":        true,
		"gpt-5.5":             true,
		"gpt-5.6-terra":       true,
		"gpt-5.6-sol":         true,
	}
	const h = "codex-cli"
	check := func(source, alias string) {
		t.Helper()
		full := agent.ResolveModelFullName(h, alias)
		if full == "" || retired[full] || retired["gpt-"+full] {
			t.Errorf("%s defaults to unavailable %q (alias %q)", source, full, alias)
		}
	}
	check("session", agent.HarnessDefaults[h])
	check("test", agent.TestModelDefaults[h])
	for tier, alias := range modelrouter.TierModels[h] {
		check(string(tier), alias)
	}
	for alias := range agent.CrossHarnessAliases[h] {
		check("cross-harness "+alias, alias)
	}
}
