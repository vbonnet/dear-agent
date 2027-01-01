package costtrack

// Prices for the models config/roles.yaml names. A test in the config package
// keeps the two in step, so changing a model there means adding its price here.
//
// Read on 2026-12-27: platform.claude.com pricing, OpenAI's GPT-6.3 Astra
// launch post, and Google's launch posts and
// cloud.google.com/vertex-ai/generative-ai/pricing (global endpoint). The post
// leaves out Astra's cache-write rate; that one is as this change's reviewer
// read it at developers.openai.com/api/docs/pricing. GPT-6 Luna is in
// pricing.go.
var (
	ClaudeOpus56 = Pricing{
		Input:      4.00,
		Output:     20.00,
		CacheWrite: 5.00, // five-minute cache
		CacheRead:  0.20,
	}

	ClaudeSonnet56 = Pricing{
		Input:      2.00,
		Output:     10.00,
		CacheWrite: 2.50, // five-minute cache
		CacheRead:  0.10,
	}

	// GPT63Astra is the rate for requests of up to 272,000 input tokens.
	GPT63Astra = Pricing{
		Input:      8.00,
		Output:     40.00,
		CacheWrite: 10.00, // 30-minute cache; 12 hours costs twice as much
		CacheRead:  0.40,
	}

	// Google bills the tokens that fill a Gemini cache as plain input, so
	// CacheWrite equals Input. From 2027-01-12 Hydrogen and later models pay
	// 1.25 times that. GetPricing knows no dates, so the higher rate would also
	// reprice older usage; it belongs here once GetPricing does.
	// Source: docs.cloud.google.com, "Context caching overview" (2026-12-24).
	Gemini4Carbon = Pricing{
		Input:      4.00,
		Output:     20.00,
		CacheWrite: 4.00,
		CacheRead:  0.20,
	}

	Gemini4Neon = Pricing{
		Input:      3.00,
		Output:     15.00,
		CacheWrite: 3.00,
		CacheRead:  0.15,
	}

	Gemini4Hydrogen = Pricing{
		Input:      1.50,
		Output:     7.50,
		CacheWrite: 1.50,
		CacheRead:  0.075,
	}
)
