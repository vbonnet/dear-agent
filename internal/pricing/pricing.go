// Package pricing is the shared source of truth for model pricing across
// ai-tools. Used by agm cost reports and (later) the Go research orchestrator.
//
// Prices are USD per 1M tokens and are approximate — list prices from
// anthropic.com, google.ai, and openai.com at the time of writing. The goal
// is truthful relative cost for budgeting, not invoice-accurate accounting.
package pricing

import (
	"strings"
	"time"
)

// ModelPrice is per-million-token pricing for a single model.
type ModelPrice struct {
	// Model is a canonical identifier. May be a short alias ("opus",
	// "sonnet", "haiku") or a full name ("claude-opus-4-6[1m]").
	Model string
	// InputPerMillion is USD per 1M input tokens.
	InputPerMillion float64
	// OutputPerMillion is USD per 1M output tokens.
	OutputPerMillion float64
	// Source identifies the rate-card authority for auditable non-placeholder entries.
	Source string
	// AsOf is the YYYY-MM-DD date on which the source price was verified.
	AsOf string
}

// UnknownModel is returned for models we have no pricing for. Callers should
// display the result as unknown rather than pretending the cost is zero.
var UnknownModel = ModelPrice{InputPerMillion: 0, OutputPerMillion: 0}

// table holds canonical prices. Lookup is case-insensitive and matches against
// both the short alias and a prefix of the full model ID.
//
// The map is intentionally flat — model families are small enough that a
// search over the whole table is cheaper to read than a tree of regexes.
var table = []ModelPrice{
	// Anthropic Claude Fable. Both generations bill the same base rates; they
	// differ only in cache-read multiplier (0.025x on 5.1 vs 0.1x on 5), which
	// this table does not model. The Pro/Max/Team free window on Fable 5 ended
	// 2026-06-23, so list price is the truthful rate for budgeting.
	// The 5.1 entry is listed first so an exact "claude-fable-5-1" lookup is
	// unambiguous even though the "fable" entry would also match it.
	{Model: "claude-fable-5-1", InputPerMillion: 10.00, OutputPerMillion: 50.00, Source: "https://platform.claude.com/docs/en/about-claude/pricing", AsOf: "2026-12-26"},
	{Model: "fable", InputPerMillion: 10.00, OutputPerMillion: 50.00, Source: "https://platform.claude.com/docs/en/about-claude/pricing", AsOf: "2026-12-26"},

	// OpenAI — GPT-6 Astra. Standard service tier, short-context band
	// (<= 272k, the model's default context window). The long-context band
	// prices at $20/$75 and the "fast" speed tier at $20/$100; this table has
	// one rate per model, so it carries the band our launches actually use.
	// "gpt-6-astra" shares no substring with the 5.x rows, so without this
	// entry it matched nothing and priced at zero.
	{Model: "gpt-6-astra", InputPerMillion: 10.00, OutputPerMillion: 50.00, Source: "https://developers.openai.com/api/docs/pricing", AsOf: "2026-09-09"},
	{Model: "astra", InputPerMillion: 10.00, OutputPerMillion: 50.00, Source: "https://developers.openai.com/api/docs/pricing", AsOf: "2026-09-09"},

	// Anthropic — Claude 4.x
	{Model: "opus", InputPerMillion: 15.00, OutputPerMillion: 75.00},
	{Model: "sonnet", InputPerMillion: 3.00, OutputPerMillion: 15.00},
	{Model: "haiku", InputPerMillion: 1.00, OutputPerMillion: 5.00},

	// OpenRouter bills a separate rate. Only this nested ID is unambiguous.
	{Model: "openrouter/google/gemini-3.8-flash", InputPerMillion: 0.825, OutputPerMillion: 4.125, Source: "https://openrouter.ai/google/gemini-3.8-flash", AsOf: "2026-12-26"},

	// Google — Gemini (best-effort; flash pricing dominated by input for our workload)
	// The introductory rate ends on 2026-12-31. LookupAt handles the cutover.
	{Model: "3.8-flash", InputPerMillion: 0.75, OutputPerMillion: 3.75, Source: "https://aistudio.google.com/docs/pricing#gemini-3.8-flash", AsOf: "2026-12-26"},
	{Model: "2.5-pro", InputPerMillion: 1.25, OutputPerMillion: 10.00},
	{Model: "3.1-pro", InputPerMillion: 1.25, OutputPerMillion: 10.00},
	{Model: "3-flash", InputPerMillion: 0.30, OutputPerMillion: 2.50},
	{Model: "3.1-flash-lite", InputPerMillion: 0.075, OutputPerMillion: 0.30},
	{Model: "2.5-flash", InputPerMillion: 0.30, OutputPerMillion: 2.50},
	{Model: "2.5-flash-lite", InputPerMillion: 0.075, OutputPerMillion: 0.30},

	// OpenAI — GPT-5.x (best-effort placeholders; adjust when Anthropic/OpenAI
	// publish authoritative rate cards).
	{Model: "5.4", InputPerMillion: 10.00, OutputPerMillion: 30.00},
	{Model: "5.4-mini", InputPerMillion: 2.00, OutputPerMillion: 8.00},
	{Model: "5.3-codex", InputPerMillion: 3.00, OutputPerMillion: 15.00},
	{Model: "5.3-codex-spark", InputPerMillion: 3.00, OutputPerMillion: 15.00},

	// OpenRouter routed model-family defaults. These are current displayed
	// input/output rates, not cache-adjusted rolling effective prices.
	{Model: "z-ai/glm-5.2", InputPerMillion: 0.93, OutputPerMillion: 3.00, Source: "https://openrouter.ai/z-ai/glm-5.2/api", AsOf: "2026-07-11"},
	{Model: "deepseek/deepseek-v4-pro", InputPerMillion: 0.435, OutputPerMillion: 0.87, Source: "https://openrouter.ai/deepseek/deepseek-v4-pro", AsOf: "2026-07-11"},
	{Model: "nvidia/nemotron-3-ultra-550b-a55b", InputPerMillion: 0.50, OutputPerMillion: 2.20, Source: "https://openrouter.ai/nvidia/nemotron-3-ultra-550b-a55b/pricing", AsOf: "2026-07-11"},
	{Model: "qwen/qwen3.6-max-preview", InputPerMillion: 1.04, OutputPerMillion: 6.24, Source: "https://openrouter.ai/qwen/qwen3.6-max-preview/pricing", AsOf: "2026-07-11"},
}

// Lookup returns a ModelPrice for model, matching on either the short alias or
// a prefix of the canonical full name. A model of "" returns UnknownModel.
//
// Matching rules (first hit wins):
//  1. Exact case-insensitive alias match.
//  2. The full model string contains the alias (handles
//     "claude-opus-4-6[1m]" → opus, "claude-sonnet-4-6" → sonnet, etc.).
func Lookup(model string) ModelPrice {
	return LookupAt(model, time.Now())
}

// LookupAt applies published rate changes at the usage time. Times before the
// cutover retain the introductory price even when a report is rebuilt later.
func LookupAt(model string, at time.Time) ModelPrice {
	if strings.EqualFold(model, "gemini-flash-3.8") {
		model = "3.8-flash"
	}
	p := lookupBase(model)
	if p.Model == "3.8-flash" && !at.Before(time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC)) {
		p.InputPerMillion = 1.50
		p.OutputPerMillion = 7.50
	}
	return p
}

func lookupBase(model string) ModelPrice {
	if model == "" {
		return UnknownModel
	}
	q := strings.ToLower(model)
	for _, p := range table {
		if strings.EqualFold(p.Model, q) {
			return p
		}
	}
	// Substring match against the canonical alias — so "claude-opus-4-6[1m]"
	// resolves to the "opus" entry.
	if p, ok := substringMatch(q); ok {
		return p
	}
	// AGY persists its public display label ("Gemini 3.8 Flash (Medium)")
	// rather than the hyphenated slug, so retry with the label folded to slug
	// form ("gemini-3.8-flash").
	if slug, ok := agyLabelSlug(q); ok {
		if p, ok := substringMatch(slug); ok {
			return p
		}
	}
	return UnknownModel
}

func substringMatch(q string) (ModelPrice, bool) {
	for _, p := range table {
		if strings.Contains(q, strings.ToLower(p.Model)) {
			return p, true
		}
	}
	return ModelPrice{}, false
}

// agyLabelSlug folds an AGY display label such as "gemini 3.8 flash (medium)"
// to its slug form "gemini-3.8-flash": the parenthesized effort suffix is
// dropped and spaces become hyphens. It reports false for any identifier that
// contains no space, since only display labels do.
func agyLabelSlug(q string) (string, bool) {
	if !strings.Contains(q, " ") {
		return "", false
	}
	name, _, _ := strings.Cut(q, "(")
	return strings.Join(strings.Fields(name), "-"), true
}

// Estimate computes cost in USD for the given model and token counts.
// Returns 0 when the model is unknown — callers that care about the
// unknown case should check Lookup directly.
func Estimate(model string, tokensIn, tokensOut int64) float64 {
	return Lookup(model).Estimate(tokensIn, tokensOut)
}

// Estimate multiplies the tokens by the rates selected for a usage period.
func (p ModelPrice) Estimate(tokensIn, tokensOut int64) float64 {
	return float64(tokensIn)/1_000_000*p.InputPerMillion +
		float64(tokensOut)/1_000_000*p.OutputPerMillion
}

// IsKnown reports whether we have pricing data for the given model.
func IsKnown(model string) bool {
	return Lookup(model) != UnknownModel
}
