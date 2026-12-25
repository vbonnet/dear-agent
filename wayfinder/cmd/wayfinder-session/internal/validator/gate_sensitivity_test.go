package validator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The gate sensitivity suite measures how well Wayfinder's content gates tell
// a substantive deliverable from a deficient one. Unit tests elsewhere prove
// each gate applies its rules; this suite asks whether those rules catch the
// defects that matter. Each case is a labeled deliverable. Good cases must
// pass (a rejection is a false alarm and fails the test). Bad cases are
// counted: the share a gate rejects is its catch rate, and the suite fails if
// that rate drops below the recorded floor. Escapes are logged by name so the
// report doubles as a to-do list for strengthening the gates.
//
// When a gate improves, raise its floor to the new rate in the same change so
// the improvement cannot silently regress.

type gateKind string

const (
	gateArchitecture gateKind = "review-architecture"
	gateADR          gateKind = "review-adr"
	gateEARS         gateKind = "ears"
)

type sensitivityCase struct {
	name   string
	gate   gateKind
	bad    bool
	defect string // what a human reviewer would object to; empty for good cases
	doc    string
}

// catchRateFloor records each gate's measured catch rate over the bad cases
// below. It is a ratchet: lower it only with a reason in the commit message.
var catchRateFloor = map[gateKind]float64{
	gateArchitecture: 4.0 / 7.0,
	gateADR:          2.0 / 4.0,
	gateEARS:         1.0 / 5.0,
}

const goodArchitecture = `# Retry budget for the AGM dispatcher

## Context
The dispatcher retries a failed harness launch immediately and without limit.
During the July provider outage this produced 14,000 launches in ten minutes
and exhausted the per-account rate limit for every other session.

## Design
Each dispatch carries a retry budget of three attempts with exponential backoff
starting at two seconds. The budget lives in the dispatch record, so a restarted
dispatcher resumes the same count instead of resetting it.

## Trade-offs
A transient outage longer than fourteen seconds now fails the dispatch instead
of waiting. We accept that because the caller already handles a failed dispatch
by rescheduling it on the next loop tick.
`

const goodADR = `# ADR-041: Store the retry budget in the dispatch record

Status: Accepted

## Context
Retry counts kept in memory reset whenever the dispatcher restarts, so a crash
loop retries forever. Two incidents in July traced back to this reset.

## Decision
Persist the attempt count and next eligible time in the dispatch record and
read them back before every launch.

## Consequences
Every retry costs one extra write to the dispatch store, which is acceptable at
the current volume of a few hundred dispatches per day.
`

const goodEARS = `# Retry budget requirements

## Requirements

**RETRY-01** When a harness launch fails, the dispatcher shall wait at least two seconds before the next attempt.

**RETRY-02** When a dispatch has failed three times, the dispatcher shall mark the dispatch failed and stop retrying.

**RETRY-03** When the dispatcher restarts, the dispatcher shall resume the attempt count stored in the dispatch record.
`

var sensitivityCases = []sensitivityCase{
	// review-architecture
	{name: "concrete design", gate: gateArchitecture, doc: goodArchitecture},
	{name: "too short", gate: gateArchitecture, bad: true, defect: "no content",
		doc: "# Design\n\n## Context\nTBD\n\n## Design\nTBD\n"},
	{name: "no title", gate: gateArchitecture, bad: true, defect: "unstructured",
		doc: strings.TrimPrefix(goodArchitecture, "# Retry budget for the AGM dispatcher\n\n")},
	{name: "missing context", gate: gateArchitecture, bad: true, defect: "no problem statement",
		doc: strings.Replace(goodArchitecture, "## Context", "## Background", 1)},
	{name: "single word repeated", gate: gateArchitecture, bad: true, defect: "filler",
		doc: "# Design\n\n## Context\n" + strings.Repeat("retry ", 40) + "\n\n## Design\n" + strings.Repeat("retry ", 40) + "\n"},
	{name: "vacuous design", gate: gateArchitecture, bad: true, defect: "says nothing specific",
		doc: `# Design for the widget

## Context
The thing needs some work so we will do some work on the thing and it will be better after we finish all of the work.

## Design
We will change the code in the right places and make sure everything keeps working well for all of the users later.
`},
	{name: "placeholder template", gate: gateArchitecture, bad: true, defect: "unfilled template",
		doc: `# [Project name] architecture

## Context
[Describe the problem this design solves, who is affected, and what evidence shows it is real.]

## Design
[Describe the components, their responsibilities, the data flow between them, and the invariants they keep.]
`},
	{name: "design contradicts itself", gate: gateArchitecture, bad: true, defect: "internally inconsistent",
		doc: `# Retry budget for the AGM dispatcher

## Context
The dispatcher must never retry a failed launch, because a retry can start two
copies of the same session and corrupt its worktree.

## Design
Each dispatch retries failed launches up to three times with exponential backoff
so transient provider errors do not fail the session.
`},

	// review-adr
	{name: "concrete ADR", gate: gateADR, doc: goodADR},
	{name: "no status", gate: gateADR, bad: true, defect: "undecided record",
		doc: strings.Replace(goodADR, "Status: Accepted\n", "", 1)},
	{name: "no decision section", gate: gateADR, bad: true, defect: "records no decision",
		doc: strings.Replace(goodADR, "## Decision", "## Thoughts", 1)},
	{name: "vacuous ADR", gate: gateADR, bad: true, defect: "decision says nothing",
		doc: `# ADR-042: Improve things

Status: Accepted

## Context
Some parts of the system could be better and people have noticed that over time.

## Decision
We decided to make the necessary improvements where they are needed going forward.
`},
	{name: "decision without alternatives or consequences", gate: gateADR, bad: true, defect: "no trade-off recorded",
		doc: `# ADR-043: Switch the dispatch store to SQLite

Status: Accepted

## Context
The dispatch store is a directory of JSON files and listing it is slow.

## Decision
Replace the JSON directory with a single SQLite database file.
`},

	// EARS
	{name: "testable requirements", gate: gateEARS, doc: goodEARS},
	{name: "not EARS", gate: gateEARS, bad: true, defect: "unparseable requirement",
		doc: "# Spec\n\n## Requirements\n\n**R-01** The dispatcher should be fast and reliable.\n"},
	{name: "always true", gate: gateEARS, bad: true, defect: "untestable",
		doc: "# Spec\n\n## Requirements\n\n**R-01** When the system runs, the system shall work correctly.\n\n**R-02** When a user does something, the system shall handle it.\n"},
	{name: "vague qualifier", gate: gateEARS, bad: true, defect: "no measurable threshold",
		doc: "# Spec\n\n## Requirements\n\n**R-01** When a harness launch fails, the dispatcher shall wait an appropriate amount of time before retrying.\n"},
	{name: "contradictory requirements", gate: gateEARS, bad: true, defect: "cannot satisfy both",
		doc: "# Spec\n\n## Requirements\n\n**R-01** When a harness launch fails, the dispatcher shall retry the launch.\n\n**R-02** When a harness launch fails, the dispatcher shall not retry the launch.\n"},
	{name: "single trivial requirement", gate: gateEARS, bad: true, defect: "does not cover the feature",
		doc: "# Spec\n\n## Requirements\n\n**R-01** When the dispatcher starts, the dispatcher shall log a line.\n"},
}

// gateRejects reports whether the gate rejected the document.
func gateRejects(t *testing.T, c sensitivityCase) bool {
	t.Helper()
	switch c.gate {
	case gateArchitecture, gateADR:
		issues, err := builtinReviewIssues(string(c.gate), c.doc)
		if err != nil {
			t.Fatalf("%s: review error: %v", c.name, err)
		}
		return len(issues) > 0
	case gateEARS:
		dir := t.TempDir()
		path := filepath.Join(dir, "SPEC-solution-requirements.md")
		if err := os.WriteFile(path, []byte(c.doc), 0o600); err != nil {
			t.Fatal(err)
		}
		return validateSpecEARS(dir, "SPEC") != nil
	default:
		t.Fatalf("%s: unknown gate %q", c.name, c.gate)
		return false
	}
}

func TestGateSensitivity(t *testing.T) {
	type tally struct {
		bad, caught int
		escapes     []string
	}
	tallies := map[gateKind]*tally{}

	for _, c := range sensitivityCases {
		rejected := gateRejects(t, c)
		if !c.bad {
			if rejected {
				t.Errorf("%s gate: false alarm on good case %q", c.gate, c.name)
			}
			continue
		}
		tl := tallies[c.gate]
		if tl == nil {
			tl = &tally{}
			tallies[c.gate] = tl
		}
		tl.bad++
		if rejected {
			tl.caught++
		} else {
			tl.escapes = append(tl.escapes, c.name+" ("+c.defect+")")
		}
	}

	for gate, floor := range catchRateFloor {
		tl := tallies[gate]
		if tl == nil || tl.bad == 0 {
			t.Errorf("%s gate: no bad cases; the floor cannot be measured", gate)
			continue
		}
		rate := float64(tl.caught) / float64(tl.bad)
		t.Logf("%s gate: caught %d of %d bad deliverables (%.0f%%); escapes: %s",
			gate, tl.caught, tl.bad, rate*100, strings.Join(tl.escapes, "; "))
		const epsilon = 1e-9
		switch {
		case rate+epsilon < floor:
			t.Errorf("%s gate: catch rate %.0f%% fell below the recorded floor %.0f%%",
				gate, rate*100, floor*100)
		case rate > floor+epsilon:
			t.Logf("%s gate: catch rate rose above the floor; raise catchRateFloor to %d.0 / %d.0",
				gate, tl.caught, tl.bad)
		}
	}
}
