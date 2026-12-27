package context

import "testing"

// TestNewModels2026_09_HarnessForms covers the identifiers the active
// harnesses actually emit for the two models registered in 2026-09. Pi and
// OpenCode use provider-qualified routes, and AGY stores its display label
// (for example "Gemini 3.8 Flash (Medium)"). Each must reach the model's own
// row: a miss silently falls back to the 200K default and overstates context
// pressure on a 1M-window model by five times.
func TestNewModels2026_09_HarnessForms(t *testing.T) {
	registry, err := NewRegistry("models.yaml")
	if err != nil {
		t.Fatalf("load registry: %v", err)
	}
	cases := map[string]int{
		"claude-fable-5-1":                      1000000,
		"anthropic/claude-fable-5-1":            1000000,
		"anthropic/claude-fable-5.1":            1000000,
		"openrouter/anthropic/claude-fable-5.1": 1000000,
		"openrouter/google/gemini-3.8-flash":    1048576,
		"gemini-3.8-flash":                      1048576,
		"google/gemini-3.8-flash":               1048576,
		"Gemini 3.8 Flash (Low)":                1048576,
		"Gemini 3.8 Flash (Medium)":             1048576,
		"Gemini 3.8 Flash (High)":               1048576,
	}
	for id, want := range cases {
		m := registry.GetModel(id)
		if m == nil {
			t.Fatalf("GetModel(%q) = nil", id)
		}
		if m.ModelID == "default" || m.MaxContextTokens != want {
			t.Errorf("GetModel(%q) = %q with %d tokens, want %d", id, m.ModelID, m.MaxContextTokens, want)
		}
	}
}
