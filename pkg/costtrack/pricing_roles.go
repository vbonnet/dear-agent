package costtrack

// Prices for the models config/roles.yaml names. A test in the config package
// keeps the two in step, so changing a model there means adding its price here.
//
// Read from the makers on 2026-12-27: platform.claude.com pricing, OpenAI's
// GPT-6.3 Astra launch post and openai.com/api (a copy from 2026-12-18), and
// Google's launch posts. Where those pages give no price for cached input,
// CacheRead is the full input price, so a report can overstate but not hide it.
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

	// GPT63Astra is the rate for prompts under 272K tokens.
	GPT63Astra = Pricing{
		Input:     8.00,
		Output:    40.00,
		CacheRead: 0.40,
	}

	// GPT6Luna is the rate for prompts under 272K tokens.
	GPT6Luna = Pricing{
		Input:     0.10,
		Output:    0.50,
		CacheRead: 0.10, // not on the page read
	}

	Gemini4Carbon = Pricing{
		Input:     4.00,
		Output:    20.00,
		CacheRead: 4.00, // not on the page read
	}

	Gemini4Neon = Pricing{
		Input:      3.00,
		Output:     15.00,
		CacheWrite: 3.75,
		CacheRead:  0.15,
	}

	Gemini4Hydrogen = Pricing{
		Input:     1.50,
		Output:    7.50,
		CacheRead: 1.50, // not on the page read
	}
)
