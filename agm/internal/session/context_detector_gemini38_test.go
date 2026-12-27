package session

import (
	"os"
	"testing"
)

// TestPiModelContextWindow_NewModels2026_09 covers the two models wired in
// 2026-09. Fable 5.1's 1M input limit is from the Anthropic Models API
// (max_input_tokens); Gemini 3.8 Flash's 1,048,576 is Google's published
// input token limit, matching the rest of the Gemini 3.x Flash line.
func TestPiModelContextWindow_NewModels2026_09(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	tests := map[string]int{
		"anthropic/claude-fable-5-1":            1000000,
		"openrouter/anthropic/claude-fable-5-1": 1000000,
		"google/gemini-3.8-flash":               1048576,
		"openrouter/google/gemini-3.8-flash":    1048576,
	}
	for model, want := range tests {
		if got := piModelContextWindow(model, os.Getenv("PI_CODING_AGENT_DIR")); got != want {
			t.Errorf("piModelContextWindow(%q) = %d, want %d", model, got, want)
		}
	}
}

// TestClaudeLogFallback_Fable covers the conversation-log fallback used when
// the status line is missing or stale. Both Fable generations have a 1M input
// window, so they must not fall back to the generic 200K Claude default, and
// the fallback cost estimate must use their published rates (Fable 5.1 reads
// cache at 0.025x input, Fable 5 at 0.1x) rather than pricing them at zero.
func TestClaudeLogFallback_Fable(t *testing.T) {
	for _, model := range []string{"claude-fable-5", "claude-fable-5-1"} {
		if got := getModelContextWindow(model); got != extendedContextWindowTokens {
			t.Errorf("getModelContextWindow(%q) = %d, want %d", model, got, extendedContextWindowTokens)
		}
	}

	want := map[string]modelPricing{
		"claude-fable-5":   {InputPerM: 10, OutputPerM: 50, CacheReadPerM: 1.00, CacheWritePerM: 12.50},
		"claude-fable-5-1": {InputPerM: 10, OutputPerM: 50, CacheReadPerM: 0.25, CacheWritePerM: 12.50},
	}
	for model, w := range want {
		got, ok := getModelPricing(model)
		if !ok || got != w {
			t.Errorf("getModelPricing(%q) = %+v, %v; want %+v, true", model, got, ok, w)
		}
	}
}
