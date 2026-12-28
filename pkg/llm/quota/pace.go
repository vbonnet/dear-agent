package quota

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// readPace fetches burn-rate readings and folds them onto the snapshot.
//
// Pace lives on CodexBar's `usage` surface, not on `dashboard`, so it takes
// a second invocation. The split is worth it: remaining percent alone
// cannot tell a healthy 50% from a 50% that will be gone in an hour, and
// that difference is the whole point of a runaway-cost guardrail.
//
// The read is best-effort. A failure leaves the snapshot's windows intact
// and simply omits pace, because a missing burn-rate reading must never
// downgrade a usable quota reading.
func (r CodexBarReader) readPace(ctx context.Context, snapshot *Snapshot, command string, runner CommandRunner, timeout time.Duration) {
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// No --provider argument: CodexBar then honors the operator's own
	// enabled-provider toggles instead of probing every vendor it knows.
	out, err := runner.Output(callCtx, command, "usage", "--format", "json", "--no-credits")
	if err != nil {
		return
	}
	byID, err := parseCodexBarPace(out)
	if err != nil || len(byID) == 0 {
		return
	}
	for i, p := range snapshot.Providers {
		snapshot.Providers[i].Pace = byID[strings.ToLower(p.SourceID)].only(func(rung *Pace) bool {
			return snapshot.budgetWith(rung.Window, p) == p.Family
		})
	}
}

// budgetWith names the budget of p's source that has the window id. A source can
// report two, and its burn rates don't say which they are for. With no such
// window, it is the source's own rather than a partner one.
func (s *Snapshot) budgetWith(id string, p ProviderQuota) string {
	if _, ok := p.window(id); ok {
		return p.Family
	}
	own := p.Family
	for _, other := range s.Providers {
		if other.SourceID != p.SourceID {
			continue
		}
		if _, ok := other.window(id); ok {
			return other.Family
		}
		if other.Family != PartnerFamily {
			own = other.Family
		}
	}
	return own
}

// codexBarUsageEntry is a deliberately narrow projection of CodexBar's
// usage payload.
//
// The usage surface has no --identity redacted mode: its JSON carries
// account emails. Declaring only these fields means encoding/json drops
// the identity while decoding, so an account address is never
// materialized into this process's memory rather than merely being
// ignored after the fact.
type codexBarUsageEntry struct {
	Provider string `json:"provider"`
	Pace     map[string]struct {
		Stage               string  `json:"stage"`
		DeltaPercent        float64 `json:"deltaPercent"`
		ExpectedUsedPercent float64 `json:"expectedUsedPercent"`
		WillLastToReset     *bool   `json:"willLastToReset"`
		ETASeconds          float64 `json:"etaSeconds"`
		Summary             string  `json:"summary"`
	} `json:"pace"`
}

// paceWindows maps the usage surface's names for a provider's windows to the
// IDs the dashboard gives the same windows.
var paceWindows = map[string]string{"primary": "session", "secondary": "weekly"}

// ParseCodexBarPace extracts burn-rate readings keyed by CodexBar provider
// id. A provider reporting pace for more than one window gets the rung that runs
// out first, because that is the budget the guardrail cares about, with any
// other overspent windows behind it.
func ParseCodexBarPace(data []byte) (map[string]*Pace, error) {
	return parseCodexBarPace(data)
}

func parseCodexBarPace(data []byte) (map[string]*Pace, error) {
	var entries []codexBarUsageEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("quota: parse codexbar usage json: %w", err)
	}
	out := make(map[string]*Pace, len(entries))
	for _, entry := range entries {
		if entry.Provider == "" || len(entry.Pace) == 0 {
			continue
		}
		rungs := make([]*Pace, 0, len(entry.Pace))
		for name, rung := range entry.Pace {
			// Only an explicit false predicts exhaustion before the reset.
			if rung.WillLastToReset == nil {
				continue
			}
			rungs = append(rungs, &Pace{
				Stage:               rung.Stage,
				DeltaPercent:        rung.DeltaPercent,
				ExpectedUsedPercent: rung.ExpectedUsedPercent,
				WillLastToReset:     *rung.WillLastToReset,
				ExhaustsIn:          time.Duration(rung.ETASeconds * float64(time.Second)),
				Summary:             rung.Summary,
				Window:              paceWindows[name],
			})
		}
		if len(rungs) == 0 {
			continue
		}
		slices.SortFunc(rungs, byUrgency)
		worst := rungs[0]
		worst.Others = slices.DeleteFunc(rungs[1:], func(p *Pace) bool { return !p.Overspending() })
		out[strings.ToLower(entry.Provider)] = worst
	}
	return out, nil
}

// byUrgency puts the burn rate that a guardrail should act on first. A window
// that will not survive to its reset outranks one that will, and then the one
// that is empty first counts. Those with no estimate follow, the larger
// overspend first. The rest only keeps the order the same on every read.
func byUrgency(a, b *Pace) int {
	if a.Overspending() != b.Overspending() {
		if a.Overspending() {
			return -1
		}
		return 1
	}
	return cmp.Or(
		cmp.Compare(a.exhaustsIn(), b.exhaustsIn()),
		cmp.Compare(b.DeltaPercent, a.DeltaPercent),
		cmp.Compare(a.Window, b.Window),
		cmp.Compare(a.Summary, b.Summary),
	)
}

// exhaustsIn is ExhaustsIn for comparing, where no estimate is the longest.
func (p *Pace) exhaustsIn() time.Duration {
	if p.ExhaustsIn <= 0 {
		return math.MaxInt64
	}
	return p.ExhaustsIn
}
