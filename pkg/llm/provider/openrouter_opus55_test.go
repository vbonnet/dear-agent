package provider

import (
	"slices"
	"testing"
)

// Existing usage can be priced without advertising a new intermediary.
func TestOpenRouterProvider_DoesNotAdvertiseOpus55(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "sk-or-test")
	p, err := NewOpenRouterProvider(OpenRouterConfig{})
	if err != nil {
		t.Fatal(err)
	}
	models := p.Capabilities().SupportedModels
	for _, id := range []string{"anthropic/claude-opus-5.5", "anthropic/claude-opus-5-5"} {
		if slices.Contains(models, id) {
			t.Errorf("unexpected intermediary route %s", id)
		}
	}
}
