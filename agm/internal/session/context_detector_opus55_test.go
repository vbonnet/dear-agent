package session

import "testing"

// TestOpus55ContextWindow covers the two Pi lookup paths. Both switch on exact
// model strings, so "claude-opus-5-5" misses every arm and returns (0, false),
// which the caller reads as "unknown model" and replaces with a conservative
// default. Opus 5.5 carries the same 1M window as Opus 5, so the detector must
// say so rather than silently shrinking the budget it reports.
func TestOpus55ContextWindow(t *testing.T) {
	direct, ok := piKnownDirectModelContextWindow("claude-opus-5-5")
	if !ok {
		t.Fatal("piKnownDirectModelContextWindow(claude-opus-5-5) reported unknown")
	}
	if direct != extendedContextWindowTokens {
		t.Errorf("direct window = %d, want %d", direct, extendedContextWindowTokens)
	}

	routed, ok := piKnownOpenRouterModelContextWindow("anthropic/claude-opus-5-5")
	if !ok {
		t.Fatal("piKnownOpenRouterModelContextWindow(anthropic/claude-opus-5-5) reported unknown")
	}
	if routed != direct {
		t.Errorf("OpenRouter window = %d, want the same as direct (%d)", routed, direct)
	}

	// The prefix map already resolves this via "claude-opus-5"; assert the
	// value so a future narrowing of that prefix cannot silently halve it.
	if got := getModelContextWindow("claude-opus-5-5"); got != extendedContextWindowTokens {
		t.Errorf("getModelContextWindow(claude-opus-5-5) = %d, want %d", got, extendedContextWindowTokens)
	}
}

// TestOpus55FallbackCostEstimate covers the conversation-log fallback used by
// non-interactive sessions. pricingTable is a longest-prefix map, and
// "claude-opus-5-5" also starts with "claude-opus-5", so without its own entry
// an Opus 5.5 transcript is costed at Opus 5's $5/$25 instead of $4/$20.
func TestOpus55FallbackCostEstimate(t *testing.T) {
	got, ok := getModelPricing("claude-opus-5-5")
	if !ok {
		t.Fatal("getModelPricing(claude-opus-5-5) reported unknown")
	}
	want := modelPricingFromCosttrack("claude-opus-5-5")
	if want.InputPerM != 4.00 || want.CacheReadPerM != 0.20 {
		t.Fatalf("costtrack claude-opus-5-5 = %+v, want $4 input and $0.20 cache read", want)
	}
	if got != want {
		t.Errorf("fallback pricing for claude-opus-5-5 = %+v, want the costtrack rate %+v", got, want)
	}

	line := `{"type":"assistant","message":{"model":"claude-opus-5-5","usage":{"input_tokens":1000000,"output_tokens":1000000}}}`
	if cost := estimateCostFromUsage("claude-opus-5-5", line); cost != 24.00 {
		t.Errorf("estimateCostFromUsage(claude-opus-5-5, 1M in + 1M out) = %.2f, want 24.00", cost)
	}
}
