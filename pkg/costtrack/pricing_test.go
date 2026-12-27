package costtrack

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestPricingConvertToPerToken(t *testing.T) {
	tests := []struct {
		name     string
		pricing  Pricing
		expected Pricing
	}{
		{
			name: "Claude 3.5 Sonnet",
			pricing: Pricing{
				Input:      3.00,
				Output:     15.00,
				CacheWrite: 3.75,
				CacheRead:  0.30,
			},
			expected: Pricing{
				Input:      0.000003,
				Output:     0.000015,
				CacheWrite: 0.00000375,
				CacheRead:  0.0000003,
			},
		},
		{
			name: "zero pricing",
			pricing: Pricing{
				Input:  0,
				Output: 0,
			},
			expected: Pricing{
				Input:  0,
				Output: 0,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := tt.pricing.ConvertToPerToken()

			assert.InDelta(t, tt.expected.Input, result.Input, 0.000000001)
			assert.InDelta(t, tt.expected.Output, result.Output, 0.000000001)
			assert.InDelta(t, tt.expected.CacheWrite, result.CacheWrite, 0.000000001)
			assert.InDelta(t, tt.expected.CacheRead, result.CacheRead, 0.000000001)
		})
	}
}

func TestGetPricing(t *testing.T) {
	tests := []struct {
		name      string
		model     string
		wantFound bool
		wantInput float64 // per-token price
	}{
		{
			name:      "Claude 3.5 Sonnet",
			model:     "claude-3-5-sonnet-20241022",
			wantFound: true,
			wantInput: 0.000003, // $3 per 1M = $0.000003 per token
		},
		{
			name:      "Claude 3.5 Haiku",
			model:     "claude-3-5-haiku-20241022",
			wantFound: true,
			wantInput: 0.000001, // $1 per 1M = $0.000001 per token
		},
		{
			name:      "Claude 3 Haiku (legacy)",
			model:     "claude-3-haiku-20240307",
			wantFound: true,
			wantInput: 0.00000025, // $0.25 per 1M
		},
		{
			name:      "Claude 4 Opus",
			model:     "claude-opus-4-6",
			wantFound: true,
			wantInput: 0.000015, // $15 per 1M = $0.000015 per token
		},
		{
			name:      "Vertex AI Claude naming",
			model:     "claude-sonnet-4-5@20250929",
			wantFound: true,
			wantInput: 0.000003, // Maps to Claude 3.5 Sonnet
		},
		{
			name:      "Gemini 2.0 Flash (free)",
			model:     "gemini-2.0-flash-exp",
			wantFound: true,
			wantInput: 0, // Free tier
		},
		{
			name:      "local provider",
			model:     "local-jaccard-v1",
			wantFound: true,
			wantInput: 0, // Local is free
		},
		{
			name:      "unknown model",
			model:     "unknown-model",
			wantFound: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pricing, found := GetPricing(tt.model)

			assert.Equal(t, tt.wantFound, found)
			if tt.wantFound {
				assert.InDelta(t, tt.wantInput, pricing.Input, 0.000000001)
			}
		})
	}
}

func TestGetPricingOrDefault(t *testing.T) {
	tests := []struct {
		name      string
		model     string
		wantInput float64
	}{
		{
			name:      "known model",
			model:     "claude-3-5-haiku-20241022",
			wantInput: 0.000001,
		},
		{
			name:      "provider-qualified opus 5",
			model:     "anthropic/claude-opus-5",
			wantInput: 0.000005,
		},
		{
			name:      "unknown model returns zero",
			model:     "unknown-model-xyz",
			wantInput: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pricing := GetPricingOrDefault(tt.model)
			assert.InDelta(t, tt.wantInput, pricing.Input, 0.000000001)
		})
	}
}

func TestProviderQualifiedOpus5PricingMatchesCanonical(t *testing.T) {
	canonical, found := GetPricing("claude-opus-5")
	assert.True(t, found)

	qualified, found := GetPricing("anthropic/claude-opus-5")
	assert.True(t, found)
	assert.Equal(t, canonical, qualified)
}

func TestPricingTableCompleteness(t *testing.T) {
	// Verify all expected models are in the table
	expectedModels := []string{
		"claude-3-5-sonnet-20241022",
		"claude-3-5-haiku-20241022",
		"claude-3-haiku-20240307",
		"claude-3-opus-20240229",
		"claude-opus-4-6",
		"claude-sonnet-4-5@20250929",
		"gemini-2.0-flash-exp",
		"gemini-1.5-pro",
		"local-jaccard-v1",
	}

	for _, model := range expectedModels {
		t.Run(model, func(t *testing.T) {
			_, found := PricingTable[model]
			assert.True(t, found, "Model %s should be in PricingTable", model)
		})
	}

	// COT-03. Cache-write and cache-read rates are independently priced.
	// A million tokens of each kind should reproduce the four published rates.
	batch := Tokens{Input: 1_000_000, Output: 1_000_000, CacheWrite: 1_000_000, CacheRead: 1_000_000}
	for model, rate := range PricingTable {
		t.Run(model+"/4-dimensions", func(t *testing.T) {
			cost := CalculateCost(batch, rate.ConvertToPerToken())
			for _, charge := range []float64{cost.Input, cost.Output, cost.CacheWrite, cost.CacheRead} {
				assert.GreaterOrEqual(t, charge, 0.0)
			}
			assert.InDelta(t, rate.Input, cost.Input, 1e-10)
			assert.InDelta(t, rate.Output, cost.Output, 1e-10)
			assert.InDelta(t, rate.CacheRead, cost.CacheRead, 1e-10)
			assert.InDelta(t, rate.CacheWrite, cost.CacheWrite, 1e-10)
			assert.InDelta(t, rate.Input+rate.Output+rate.CacheRead+rate.CacheWrite, cost.Total, 1e-10)
		})
	}
}

func TestResolveModelAlias(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "opus alias", input: "opus", want: "claude-opus-4-8"},
		{name: "sonnet alias", input: "sonnet", want: "claude-sonnet-4-5@20250929"},
		{name: "haiku alias", input: "haiku", want: "claude-3-5-haiku-20241022"},
		{name: "full model ID passthrough", input: "claude-opus-4-6", want: "claude-opus-4-6"},
		{name: "unknown passthrough", input: "gpt-4", want: "gpt-4"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ResolveModelAlias(tt.input)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestGetPricingWithAlias(t *testing.T) {
	// GetPricing should resolve aliases before lookup
	pricing, found := GetPricing("opus")
	assert.True(t, found, "alias 'opus' should resolve")
	assert.InDelta(t, 0.000015, pricing.Input, 0.000000001)

	pricing, found = GetPricing("haiku")
	assert.True(t, found, "alias 'haiku' should resolve")
	assert.InDelta(t, 0.000001, pricing.Input, 0.000000001)
}

func TestAllAliasesResolveToKnownModels(t *testing.T) {
	for alias, canonical := range ModelAliases {
		t.Run(alias, func(t *testing.T) {
			_, found := PricingTable[canonical]
			assert.True(t, found, "alias %q maps to %q which is not in PricingTable", alias, canonical)
		})
	}
}

// Every alias AGM advertises must price, not just every alias this package
// happens to know.
//
// agm/internal/agent/models.go registers "astra" and "6-astra" as public
// spellings of gpt-6-astra, but neither was in ModelAliases, so a caller that
// kept the alias missed the rate row and GetPricingOrDefault silently returned
// zero. Registering a model at a nonzero rate and then billing it at zero
// through its own advertised name is the failure the registration exists to
// prevent.
func TestAdvertisedAstraAliasesPrice(t *testing.T) {
	full, found := GetPricing("gpt-6-astra")
	assert.True(t, found, "the canonical Astra id must price")
	assert.Positive(t, full.Input, "Astra must not price at zero")

	for _, alias := range []string{"astra", "6-astra"} {
		t.Run(alias, func(t *testing.T) {
			pricing, ok := GetPricing(alias)
			assert.True(t, ok, "advertised alias %q must resolve to a rate row", alias)
			assert.InDelta(t, full.Input, pricing.Input, 0.000000001,
				"alias %q must price identically to the canonical id", alias)
			assert.InDelta(t, full.Output, pricing.Output, 0.000000001)

			// The path the finding named: a caller that kept the alias.
			byDefault := GetPricingOrDefault(alias)
			assert.InDelta(t, full.Input, byDefault.Input, 0.000000001,
				"GetPricingOrDefault(%q) fell back to a default instead of Astra's rate", alias)
		})
	}
}

func TestGemini38FlashOfferBoundary(t *testing.T) {
	cutover := time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC)
	for _, name := range []string{"gemini-3.8-flash", "google/gemini-3.8-flash", "gemini-flash-3.8", "Gemini 3.8 Flash (Medium)"} {
		before, ok := GetPricingAt(name, cutover.Add(-time.Nanosecond))
		if !ok || before != (Pricing{Input: 0.75, Output: 3.75, CacheRead: 0.075}).ConvertToPerToken() {
			t.Errorf("%s before expiry: %+v", name, before)
		}
		after, ok := GetPricingAt(name, cutover)
		if !ok || after != (Pricing{Input: 1.50, Output: 7.50, CacheRead: 0.15}).ConvertToPerToken() {
			t.Errorf("%s at expiry: %+v", name, after)
		}
	}
}

func TestHistoricalVendorRates(t *testing.T) {
	at := time.Date(2026, time.December, 26, 0, 0, 0, 0, time.UTC)
	for id, want := range map[string]Pricing{
		"openrouter/google/gemini-3.8-flash":    {Input: 0.825, Output: 4.125, CacheRead: 0.0825, CacheWrite: 0.0416666666666667},
		"openrouter/anthropic/claude-fable-5.1": {Input: 10, Output: 50, CacheRead: 0.25, CacheWrite: 12.5},
		"fable5.1":                              {Input: 10, Output: 50, CacheRead: 0.25, CacheWrite: 12.5},
	} {
		if got, ok := GetPricingAt(id, at); !ok || got != want.ConvertToPerToken() {
			t.Errorf("GetPricingAt(%q) = %+v, %t", id, got, ok)
		}
	}
}
