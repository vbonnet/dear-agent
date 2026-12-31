package costtrack

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// One call priced by hand for each model, with every kind of token in it. The
// config package compares input and output prices only, so without this a wrong
// cache price reaches the cost reports unnoticed.
func TestRoleModelsChargeCachedTokens(t *testing.T) {
	call := Tokens{Input: 100_000, CacheRead: 120_000, CacheWrite: 52_000, Output: 2_000}
	for model, dollars := range map[string]float64{
		"claude-opus-5-6":   0.7240,
		"claude-sonnet-5-6": 0.3620,
		"gpt-6.3-astra":     1.4480,
		"gpt-6.2-sol":       0.3620,
		"gpt-6-luna":        0.0187,
		"6-luna":            0.0187,
		"openai/gpt-6-luna": 0.0187,
		// Google bills these cache writes as plain input until 2027-01-12.
		"gemini-4-carbon":   0.6720,
		"gemini-4-neon":     0.5040,
		"gemini-4-hydrogen": 0.2520,
	} {
		price, ok := GetPricing(model)
		if !ok {
			t.Errorf("%s has no price", model)
			continue
		}
		assert.InDelta(t, dollars, CalculateCost(call, price).Total, 1e-9, model)
	}
}

// Pi and OpenRouter put the vendor in front of a model's name.
func TestRoleModelsCostTheSameWithTheirVendorNamed(t *testing.T) {
	for _, qualified := range []string{
		"anthropic/claude-opus-5-6",
		"anthropic/claude-sonnet-5-6",
		"openai/gpt-6.3-astra",
		"openai/gpt-6-luna",
		"google/gemini-4-carbon",
		"google/gemini-4-neon",
		"google/gemini-4-hydrogen",
	} {
		_, bare, _ := strings.Cut(qualified, "/")
		want, ok := GetPricing(bare)
		assert.True(t, ok, bare)
		got, ok := GetPricing(qualified)
		assert.True(t, ok, qualified)
		assert.Equal(t, want, got, qualified)
	}
}
