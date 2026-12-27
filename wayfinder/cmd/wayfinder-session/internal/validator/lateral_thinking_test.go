package validator

import (
	"math"
	"strings"
	"testing"
)

// Approach bodies as they appear in real PLAN-design.md files. The similarity
// check compares these, so the tests use them rather than synthetic strings.
const (
	cacheAsideBody = `
Put a read-through cache in front of the catalog service. Reads check Redis
first and fall back to PostgreSQL on a miss; writes invalidate the key.

**Pros:**
- Cuts read latency for hot products
- No schema change

**Cons:**
- Stale reads until invalidation lands
`
	materializedViewBody = `
Precompute the product listing as a materialized view refreshed by a
nightly job, and serve reads from the view instead of joining at request time.

**Pros:**
- Predictable query cost
- Stays inside PostgreSQL

**Cons:**
- Listing lags writes by up to a day
`
)

func approxEqual(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// Jaccard similarity is a property of the two word sets: repeating a word
// adds nothing to either set, so it cannot raise the score above 1.
func TestCalculateSimilarity_RepeatedWordsDoNotInflateScore(t *testing.T) {
	if got := calculateSimilarity("cache", "cache cache cache"); !approxEqual(got, 1.0) {
		t.Errorf(`sim("cache", "cache cache cache") = %.2f, want 1.00 (both sets are {cache})`, got)
	}
	repeated := cacheAsideBody + strings.Repeat(" Redis cache invalidation", 20)
	if got := calculateSimilarity(cacheAsideBody, repeated); got < 0 || got > 1 {
		t.Errorf("similarity %.2f outside [0, 1]", got)
	}
}

func TestCalculateSimilarity_IsSymmetric(t *testing.T) {
	// The second body repeats words the first already uses, which is where a
	// count-based overlap made the score depend on argument order.
	repetitive := materializedViewBody + "\nRefresh the view, refresh the view index, refresh the view stats.\n"
	ab := calculateSimilarity(cacheAsideBody, repetitive)
	ba := calculateSimilarity(repetitive, cacheAsideBody)
	if !approxEqual(ab, ba) {
		t.Errorf("similarity depends on argument order: %.4f vs %.4f", ab, ba)
	}
}

func TestCalculateSimilarity_IsSetJaccard(t *testing.T) {
	// Ten distinct words against one of them repeated nine times: the sets
	// share one word out of ten, so the score is 0.1.
	ten := "redis cache catalog reads writes invalidate postgresql latency products schema"
	nine := strings.TrimSpace(strings.Repeat("cache ", 9))
	for _, pair := range [][2]string{{ten, nine}, {nine, ten}} {
		if got := calculateSimilarity(pair[0], pair[1]); !approxEqual(got, 0.1) {
			t.Errorf("sim(%q, %q) = %.2f, want 0.10", pair[0], pair[1], got)
		}
	}
}

// A long approach that keeps returning to the words of a shorter one is not a
// copy of it. Counting every repetition as overlap rejected this plan as "too
// similar".
func TestLateralThinking_RepetitiveApproachIsNotTooSimilar(t *testing.T) {
	content := `# PLAN: speed up the product listing

## Approach A: Cache-aside
` + cacheAsideBody + `
## Approach B: Bigger cache
` + strings.Repeat("Read from the cache. Invalidate the cache on writes. ", 12) + `
Keep the catalog service in front of the cache.

**Pros:**
- Cuts read latency

**Cons:**
- Stale reads

## Approach C: Materialized view
` + materializedViewBody

	if err := validateLateralThinkingEnhanced(content, "PLAN", "/tmp/PLAN-design.md"); err != nil {
		t.Fatalf("distinct approaches rejected: %v", err)
	}
}

// The last approach ends at the next heading of its own level or higher, so a
// later "Chosen design" section cannot lend it the pros and cons it lacks.
func TestLateralThinking_LastApproachEndsAtNextSection(t *testing.T) {
	content := `# PLAN: speed up the product listing

## Approach A: Cache-aside
` + cacheAsideBody + `
## Approach B: Materialized view
` + materializedViewBody + `
## Approach C: Denormalize into the search index

Write listing fields into the search index on every product update and serve
the listing page from the index.

## Chosen design

Approach A. It ships this sprint and needs no schema change.

**Pros:**
- Smallest change

**Cons:**
- Invalidation bugs show up as stale prices

## Rollout

Enable behind the catalog_cache flag for 5% of traffic, then 100%.
`
	err := validateLateralThinkingEnhanced(content, "PLAN", "/tmp/PLAN-design.md")
	if err == nil || !strings.Contains(err.Error(), "Approach 3 (Denormalize into the search index) missing tradeoff analysis") {
		t.Fatalf("want Approach 3 rejected for missing tradeoffs, got %v", err)
	}
}

func TestExtractApproaches_SectionBoundaries(t *testing.T) {
	content := "# PLAN: speed up the product listing\n\n" +
		"## Approaches\n\n" +
		"### Approach 1: Cache-aside\n" + cacheAsideBody + "\n" +
		"### Approach 2: Materialized view\n" + materializedViewBody + "\n" +
		"### Approach 3: Search index\n\n" +
		"Serve the listing from the search index.\n\n" +
		"#### Tradeoffs:\n\nFast reads, but a second write path.\n\n" +
		"```sh\n# backfill the index before switching reads\nmake reindex\n```\n\n" +
		"Reads switch once the backfill finishes.\n\n" +
		"## Test plan\n\nLoad test the listing at 2x peak.\n"

	approaches := extractApproaches(content)
	if len(approaches) != 3 {
		t.Fatalf("got %d approaches, want 3", len(approaches))
	}
	last := approaches[2].Content
	for _, kept := range []string{"#### Tradeoffs:", "Reads switch once the backfill finishes."} {
		if !strings.Contains(last, kept) {
			t.Errorf("last approach lost %q (deeper headings, and prose after a fenced comment, belong to it):\n%s", kept, last)
		}
	}
	if strings.Contains(last, "make reindex") {
		t.Errorf("fenced code counts as the approach's prose:\n%s", last)
	}
	if strings.Contains(last, "Test plan") || strings.Contains(last, "Load test") {
		t.Errorf("last approach ran past the next level-2 heading:\n%s", last)
	}
	if strings.Contains(approaches[0].Content, "Approach 2") {
		t.Errorf("first approach ran into the second:\n%s", approaches[0].Content)
	}
}

// thirdApproach is a complete approach, so a plan with two others passes when
// it counts and fails when it does not.
const thirdApproach = `Approach C: Search index

Serve the listing from the search index, written on every product update.

**Pros:**
- One query per page

**Cons:**
- A second write path
`

func planWithTwoApproaches(rest string) string {
	return "# PLAN: speed up the product listing\n\n" +
		"## Approach A: Cache-aside\n" + cacheAsideBody + "\n" +
		"## Approach B: Materialized view\n" + materializedViewBody + "\n" + rest
}

// Only what a reader sees is an alternative that was considered. A template or
// an example that spells out a third approach is not one.
func TestLateralThinking_HiddenApproachIsNotAnAlternative(t *testing.T) {
	indented := "    ## " + strings.ReplaceAll(thirdApproach, "\n", "\n    ")
	for name, hidden := range map[string]string{
		"fenced example":       "```markdown\n## " + thirdApproach + "```\n",
		"tilde fence":          "~~~\n## " + thirdApproach + "~~~\n",
		"HTML comment":         "<!--\n## " + thirdApproach + "-->\n",
		"indented code":        "Template:\n\n" + indented + "\n",
		"quoted earlier draft": "> ## " + strings.ReplaceAll(thirdApproach, "\n", "\n> ") + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			err := validateLateralThinkingEnhanced(planWithTwoApproaches("## Notes\n\n"+hidden), "PLAN", "/tmp/PLAN-design.md")
			if err == nil || !strings.Contains(err.Error(), "found 2 approach(es)") {
				t.Fatalf("want 2 approaches found, got %v", err)
			}
		})
	}
}

// Every heading Markdown renders as one counts, both as an approach and as the
// end of the approach before it.
func TestLateralThinking_HeadingForms(t *testing.T) {
	const noTradeoffs = "Approach C: Search index\n\nServe the listing from the search index.\n\n"
	const borrowed = "\n\n**Pros:**\n- Smallest change\n\n**Cons:**\n- Stale prices\n"
	const missing = "Approach 3 (Search index) missing tradeoff analysis"
	for _, tc := range []struct {
		name, rest, wantErr string
	}{
		{"indented heading beside a commented template", "<!--\n## Approach X: Name\n-->\n\n   ## " + thirdApproach, ""},
		{"heading without a name", "## " + strings.Replace(thirdApproach, "Approach C: Search index", "Approach C", 1), ""},
		{"closing hashes", "## " + strings.Replace(thirdApproach, "index\n", "index ##\n", 1), ""},
		{"Setext approach heading", strings.Replace(thirdApproach, "index\n", "index\n--------\n", 1), ""},
		{"Setext approach heading wrapped over two lines", "Notes on the options.\n\n" + strings.Replace(thirdApproach, "Search index\n", "Search\nindex\n-----\n", 1), ""},
		{"wrapped name in the message", strings.Replace(noTradeoffs, "Search index\n", "Search\nindex\n-----\n", 1), missing},
		{"Setext heading ends the approach", "## " + noTradeoffs + "Chosen design\n-------------" + borrowed, missing},
		{"indented heading ends the approach", "## " + noTradeoffs + "   ## Chosen design" + borrowed, missing},
		{"tradeoffs only in a comment", "## " + noTradeoffs + "<!--" + borrowed + "-->\n", missing},
		{"nested analysis headings stay in the approach", "## " + noTradeoffs + "### Analysis\n\n#### Tradeoffs:\n\nFast reads, a second write path.\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateLateralThinkingEnhanced(planWithTwoApproaches(tc.rest), "PLAN", "/tmp/PLAN-design.md")
			if tc.wantErr == "" && err != nil {
				t.Fatalf("plan rejected: %v", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("got %v, want an error containing %q", err, tc.wantErr)
			}
		})
	}
}
