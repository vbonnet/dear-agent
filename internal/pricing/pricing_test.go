package pricing

import "testing"

func TestLookup_Alias(t *testing.T) {
	cases := []struct {
		model string
		in    float64
		out   float64
	}{
		{"fable", 10.00, 50.00},
		{"claude-fable-5", 10.00, 50.00}, // full name resolves via substring
		{"opus", 15.00, 75.00},
		{"sonnet", 3.00, 15.00},
		{"haiku", 1.00, 5.00},
		{"fable", 10.00, 50.00},
		{"Opus", 15.00, 75.00},  // case-insensitive
		{"SONNET", 3.00, 15.00}, // case-insensitive
		{"FABLE", 10.00, 50.00}, // case-insensitive
	}
	for _, c := range cases {
		p := Lookup(c.model)
		if p.InputPerMillion != c.in || p.OutputPerMillion != c.out {
			t.Errorf("Lookup(%q) = {%f, %f}, want {%f, %f}",
				c.model, p.InputPerMillion, p.OutputPerMillion, c.in, c.out)
		}
	}
}

func TestLookup_FullName(t *testing.T) {
	// Full names should resolve via substring match.
	cases := []struct {
		model string
		want  string // expected alias
	}{
		{"claude-opus-4-6[1m]", "opus"},
		{"claude-sonnet-4-6", "sonnet"},
		{"claude-haiku-4-5", "haiku"},
		{"claude-fable-5", "fable"},
	}
	for _, c := range cases {
		p := Lookup(c.model)
		expected := Lookup(c.want)
		if p != expected {
			t.Errorf("Lookup(%q) = %+v, want same as Lookup(%q) = %+v",
				c.model, p, c.want, expected)
		}
	}
}

func TestLookup_Unknown(t *testing.T) {
	p := Lookup("nonexistent-model-xyz")
	if p != UnknownModel {
		t.Errorf("Lookup(unknown) = %+v, want UnknownModel", p)
	}
	p = Lookup("")
	if p != UnknownModel {
		t.Errorf("Lookup(\"\") = %+v, want UnknownModel", p)
	}
}

func TestEstimate(t *testing.T) {
	// 1M opus input tokens = $15
	got := Estimate("opus", 1_000_000, 0)
	if got < 14.99 || got > 15.01 {
		t.Errorf("Estimate(opus, 1M, 0) = %f, want ~15.00", got)
	}
	// 1M sonnet output tokens = $15
	got = Estimate("sonnet", 0, 1_000_000)
	if got < 14.99 || got > 15.01 {
		t.Errorf("Estimate(sonnet, 0, 1M) = %f, want ~15.00", got)
	}
	// Unknown model → 0
	got = Estimate("nonexistent", 1_000_000, 1_000_000)
	if got != 0 {
		t.Errorf("Estimate(unknown) = %f, want 0", got)
	}
}

func TestIsKnown(t *testing.T) {
	if !IsKnown("opus") {
		t.Error("opus should be known")
	}
	if !IsKnown("claude-sonnet-4-6[1m]") {
		t.Error("full Claude name should resolve")
	}
	if IsKnown("nonexistent-model") {
		t.Error("nonexistent should not be known")
	}
}

func TestOpenRouterFamilyDefaultsHaveSourcedPricing(t *testing.T) {
	models := []string{
		"z-ai/glm-5.2",
		"deepseek/deepseek-v4-pro",
		"nvidia/nemotron-3-ultra-550b-a55b",
		"qwen/qwen3.6-max-preview",
	}
	for _, model := range models {
		price := Lookup(model)
		if price == UnknownModel || price.InputPerMillion <= 0 || price.OutputPerMillion <= 0 {
			t.Errorf("Lookup(%q) = %+v, want priced model", model, price)
		}
		if price.Source == "" || price.AsOf == "" {
			t.Errorf("Lookup(%q) lacks pricing provenance: %+v", model, price)
		}
	}
}

// Opus should be meaningfully more expensive than Sonnet — regression guard
// for the "flip default to sonnet" decision.
func TestOpusCostsMoreThanSonnet(t *testing.T) {
	opus := Lookup("opus")
	sonnet := Lookup("sonnet")
	if opus.InputPerMillion <= sonnet.InputPerMillion*2 {
		t.Errorf("expected opus input price to be >2x sonnet, got opus=%f sonnet=%f",
			opus.InputPerMillion, sonnet.InputPerMillion)
	}
	if opus.OutputPerMillion <= sonnet.OutputPerMillion*2 {
		t.Errorf("expected opus output price to be >2x sonnet, got opus=%f sonnet=%f",
			opus.OutputPerMillion, sonnet.OutputPerMillion)
	}
}

// TestAstraPricedAboveTerra guards the substring trap in Lookup. "gpt-6-astra"
// shares no prefix with the 5.x rows, so before it had its own row it matched
// nothing and priced at zero. Astra is the most expensive OpenAI tier we route
// to, so a zero there understates spend on exactly the model that costs most.
func TestAstraPricedAboveTerra(t *testing.T) {
	astra := Lookup("gpt-6-astra")
	if astra.InputPerMillion == 0 || astra.OutputPerMillion == 0 {
		t.Fatalf("gpt-6-astra priced at zero: %+v", astra)
	}
	if astra.InputPerMillion != 10.00 || astra.OutputPerMillion != 50.00 {
		t.Errorf("gpt-6-astra = $%.2f/$%.2f, want $10.00/$50.00 standard short-context rate",
			astra.InputPerMillion, astra.OutputPerMillion)
	}
	if astra.Source == "" || astra.AsOf == "" {
		t.Errorf("gpt-6-astra rate must carry Source and AsOf provenance, got %+v", astra)
	}
}

// TestAstraAliasResolves covers the short alias the codex registry exposes.
func TestAstraAliasResolves(t *testing.T) {
	if got := Lookup("astra"); got.InputPerMillion != 10.00 {
		t.Errorf("Lookup(astra) = %+v, want the $10.00 input rate", got)
	}
}

// TestOpus55DoesNotInheritOpus4xRate covers PRICING-12. Lookup falls back to a
// substring scan, and "claude-opus-5-5" contains "opus", so without its own row
// it silently resolves to the Claude 4.x Opus rate of $15/$75 — not a zero that
// a caller can detect as missing, but a confident number that is nearly four
// times the real input price. A wrong-but-plausible rate is worse than an
// unknown one because nothing downstream flags it.
func TestOpus55DoesNotInheritOpus4xRate(t *testing.T) {
	got := Lookup("claude-opus-5-5")

	if got == UnknownModel {
		t.Fatal("claude-opus-5-5 is unpriced; it needs its own rate row")
	}
	if got.InputPerMillion != 4.00 || got.OutputPerMillion != 20.00 {
		t.Errorf("claude-opus-5-5 = $%.2f/$%.2f per Mtok, want $4.00/$20.00",
			got.InputPerMillion, got.OutputPerMillion)
	}
	if opus4x := Lookup("claude-opus-4-8"); got.InputPerMillion == opus4x.InputPerMillion {
		t.Errorf("claude-opus-5-5 resolved to the Claude 4.x Opus row ($%.2f input); the substring scan swallowed it",
			opus4x.InputPerMillion)
	}
	if got.Source == "" || got.AsOf == "" {
		t.Errorf("claude-opus-5-5 row is missing provenance: Source=%q AsOf=%q (PRICING-10)", got.Source, got.AsOf)
	}
}

// TestOpus55AliasesPriceAtOpus55Rate covers the spawn warning in
// `agm session new`, which hands the alias the user typed straight to Lookup.
// "opus5.5" and "opus55" contain "opus", so without rows of their own the
// substring scan reports the Claude 4.x $15/$75 rate for a $4/$20 model.
func TestOpus55AliasesPriceAtOpus55Rate(t *testing.T) {
	want := Lookup("claude-opus-5-5")
	for _, alias := range []string{"opus5.5", "opus55", "anthropic/claude-opus-5-5", "anthropic/claude-opus-5.5", "openrouter/anthropic/claude-opus-5.5"} {
		got := Lookup(alias)
		if got.Source == "" || got.AsOf == "" {
			t.Errorf("Lookup(%q) has no source date or rate card", alias)
		}
		if got.InputPerMillion != want.InputPerMillion || got.OutputPerMillion != want.OutputPerMillion {
			t.Errorf("Lookup(%q) = $%.2f/$%.2f, want the claude-opus-5-5 rate $%.2f/$%.2f",
				alias, got.InputPerMillion, got.OutputPerMillion, want.InputPerMillion, want.OutputPerMillion)
		}
	}
}
