package ops

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func analyzeJobRetro(t *testing.T, text string) *AnalyzeRetroResult {
	t.Helper()
	path := filepath.Join(t.TempDir(), "retro.md")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: path, AllLenses: true})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func wantPrior(t *testing.T, text string, score int, want ...string) {
	t.Helper()
	lens := analyzeJobRetro(t, text).Lenses.Recurrence
	got := slices.Sorted(slices.Values(lens.PriorInstances))
	if !slices.Equal(got, want) || lens.Score != score {
		t.Errorf("prior instances %v with score %d, want %v with score %d", got, lens.Score, want, score)
	}
}

func TestJobFollowUpsAreNotPriorIncidents(t *testing.T) {
	wantPrior(t, `# Retro: a typo broke startup (ce-own1)

## Define

A typo in the settings broke startup.

## Refine

- [ ] Validate settings when they load (ce-fix1)
- [ ] Add a startup smoke test (ce-fix2)
`, 0)
}

func TestJobCitedInAParagraph(t *testing.T) {
	wantPrior(t, `# Retro: slow deploys (ce-own1)

The previous outage, ce-old1, had the same cause.

Tracked in ce-new1.
`, 1, "ce-old1")
}

func TestJobCitationWrapsOntoTheNextLine(t *testing.T) {
	wantPrior(t, `# Retro: slow deploys (ce-own1)

## Define

This failure was previously documented in
ce-old1 and ce-old2.

We filed ce-new1.
`, 2, "ce-old1", "ce-old2")
}

func TestJobSectionWithSubsections(t *testing.T) {
	wantPrior(t, `# Retro: slow deploys (ce-own1)

## Previous incidents

- ce-old1

### Cache poisoning

See ce-old2.

## Refine

- [ ] Warm the cache (ce-new1)
`, 2, "ce-old1", "ce-old2")
}

func TestJobBeadInTheHeading(t *testing.T) {
	wantPrior(t, `# Retro: slow deploys (ce-own1)

## Previous incident: ce-old1

The cache was cold.

## Refine

Warm it (ce-new1).
`, 1, "ce-old1")
}

func TestJobListAfterALeadIn(t *testing.T) {
	wantPrior(t, `# Retro: slow deploys (ce-own1)

Prior incidents:
- ce-old1
- ce-old2

Follow-ups we filed:
- ce-new1
`, 2, "ce-old1", "ce-old2")
}

func TestJobNeighbouringListItem(t *testing.T) {
	wantPrior(t, `# Retro: slow deploys (ce-own1)

## Refine

- [ ] Keep the earlier workaround until the end of the month
- [ ] Warm the cache (ce-new1)
`, 0)
}

func TestJobOtherLensesAreUnchanged(t *testing.T) {
	result := analyzeJobRetro(t, `# Retro: slow deploys (ce-own1)

## Refine

- [ ] Warm the cache (ce-new1)
`)
	for _, action := range result.Lenses.Remediation.Actions {
		if action.Bead == "ce-new1" {
			return
		}
	}
	t.Errorf("remediation = %+v, want the action for ce-new1", result.Lenses.Remediation)
}
