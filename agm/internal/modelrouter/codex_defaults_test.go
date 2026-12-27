package modelrouter_test

import (
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/agent"
	"github.com/vbonnet/dear-agent/agm/internal/modelrouter"
	"github.com/vbonnet/dear-agent/internal/pricing"
	"github.com/vbonnet/dear-agent/pkg/costtrack"
)

// Update this denylist from https://learn.chatgpt.com/docs/models when
// Codex retires models for ChatGPT sign-in. Explicit historical IDs may stay.
func TestCodexDefaultsAvoidRetiredModels(t *testing.T) {
	retired := map[string]bool{
		"gpt-5.3-codex":       true,
		"gpt-5.3-codex-spark": true,
		"gpt-5.4":             true,
		"gpt-5.4-mini":        true,
		"gpt-5.5":             true,
		"gpt-5.6-terra":       true,
		"gpt-5.6-sol":         true,
	}
	for source, alias := range codexDefaults() {
		full := agent.ResolveModelFullName(codex, alias)
		if full == "" || retired[full] || retired["gpt-"+full] {
			t.Errorf("%s defaults to unavailable %q (alias %q)", source, full, alias)
		}
	}
}

// A model without a rate costs zero in every report. PRICING-09 to PRICING-11
// ask for the rate, its source, and its date when routing starts.
func TestCodexDefaultsHavePrices(t *testing.T) {
	for source, alias := range codexDefaults() {
		full := agent.ResolveModelFullName(codex, alias)
		row := pricing.Lookup(full)
		if row == pricing.UnknownModel || row.Source == "" || row.AsOf == "" {
			t.Errorf("%s default %q has no sourced budget rate: %+v", source, full, row)
		}
		rate, ok := costtrack.GetPricing(full)
		if !ok || rate.Input <= 0 || rate.Output <= 0 {
			t.Errorf("%s default %q has no cost rate: %+v", source, full, rate)
		}
	}
}

const codex = "codex-cli"

// codexDefaults lists every model AGM picks for Codex by itself.
func codexDefaults() map[string]string {
	defaults := map[string]string{
		"session": agent.HarnessDefaults[codex],
		"test":    agent.TestModelDefaults[codex],
	}
	for tier, alias := range modelrouter.TierModels[codex] {
		defaults["tier "+string(tier)] = alias
	}
	for alias := range agent.CrossHarnessAliases[codex] {
		defaults["cross-harness "+alias] = alias
	}
	return defaults
}
