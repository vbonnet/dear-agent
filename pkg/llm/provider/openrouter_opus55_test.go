package provider

import (
	"slices"
	"testing"
)

// TestOpenRouterProvider_CapabilitiesIncludeOpus55 keeps the shared provider
// catalog in step with AGM, which advertises "opus5.5" and "opus55" under the
// openrouter harness as anthropic/claude-opus-5-5. A client that discovers
// models through Capabilities would otherwise treat it as unsupported.
func TestOpenRouterProvider_CapabilitiesIncludeOpus55(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "sk-or-test")

	p, err := NewOpenRouterProvider(OpenRouterConfig{})
	if err != nil {
		t.Fatalf("NewOpenRouterProvider() error = %v", err)
	}

	if models := p.Capabilities().SupportedModels; !slices.Contains(models, "anthropic/claude-opus-5-5") {
		t.Errorf("SupportedModels = %v, want it to include anthropic/claude-opus-5-5", models)
	}
}
