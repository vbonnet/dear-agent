// Package quota reads per-provider remaining-quota readings from a local
// meter and reduces them to a routing decision.
//
// The package owns three concerns, in layers:
//
//  1. Reader — pulls a Snapshot from some local source. CodexBarReader is
//     the shipped implementation; it shells out to the codexbar CLI.
//  2. Policy — reduces a Snapshot to a per-family Decision (healthy,
//     deprioritized, avoid) using operator-set thresholds.
//  3. Meter — caches a Snapshot, refreshes it off the request path, and
//     exposes the decision to routers as a candidate ordering.
//
// Every layer is fail-safe in the same direction: a missing, stale, or
// unreadable reading yields "unknown", and unknown always routes exactly
// as the caller would have routed without this package. Quota data can
// only demote a provider, never promote one or block a role outright.
//
// See docs/adr/ADR-038-codexbar-quota-routing.md for the design.
package quota

import (
	"slices"
	"time"
)

// Availability records whether a provider produced a usable reading and,
// when it did not, why. It exists so that an operator (and the router)
// can tell a credential problem apart from genuine exhaustion: a provider
// nobody can read is not a provider that is out of quota.
type Availability string

const (
	// AvailabilityOK means the provider reported at least one usage window.
	AvailabilityOK Availability = "ok"

	// AvailabilityDisabled means the meter knows the provider but the
	// operator has switched it off, so no reading is expected.
	AvailabilityDisabled Availability = "disabled"

	// AvailabilityAuthRequired means the meter could not authenticate to
	// the provider. Remaining quota is unknown, not zero.
	AvailabilityAuthRequired Availability = "auth_required"

	// AvailabilityUnavailable means the meter failed to produce a reading
	// for some other reason (timeout, unsupported provider, parse gap).
	AvailabilityUnavailable Availability = "unavailable"
)

// Known reports whether the availability carries a usable quota reading.
func (a Availability) Known() bool { return a == AvailabilityOK }

// Snapshot is one reading of every provider the meter knows about.
type Snapshot struct {
	// Source names the reader that produced this snapshot, e.g. "codexbar".
	Source string

	// SourceVersion is the reader-reported version of the underlying tool,
	// recorded so a schema regression is attributable.
	SourceVersion string

	// GeneratedAt is when the source produced the reading, not when this
	// process parsed it. Freshness is judged against this.
	GeneratedAt time.Time

	// StaleAfter is the source's own opinion of how long the reading
	// stays good. It is advisory: Policy.MaxSnapshotAge decides. It is
	// reported so an operator can tune the policy against the number the
	// meter itself publishes rather than guessing.
	StaleAfter time.Duration

	// Providers is one entry per budget the source reported. Several can feed
	// one provider family.
	Providers []ProviderQuota
}

// ProviderQuota is the reading for one provider family, such as
// "anthropic", "openai", or "gemini".
type ProviderQuota struct {
	// Family is the dear-agent provider family, as returned by
	// provider.Resolver. This is the key routing joins on.
	Family string

	// SourceID is the meter's own name for the provider ("claude",
	// "codex", "antigravity"). Kept for diagnostics: one family can be
	// fed by more than one source id.
	SourceID string

	// Account identifies which account the reading covers. Redacted by
	// the reader — never a full address.
	Account string

	// Plan is the subscription tier the source reported, e.g. "Pro 20x".
	Plan string

	// Availability says whether Windows is usable and, if not, why.
	Availability Availability

	// Note carries the source's own explanation when Availability is not
	// OK, or a soft warning when it is OK despite a partial failure.
	Note string

	// Windows is every sub-budget the provider reports: rolling session
	// windows, weekly caps, and any provider-specific extras.
	Windows []Window

	// Pace is the burn-rate reading: how consumption compares to the
	// straight-line pace that would exactly exhaust the window at its
	// reset. Nil when the source did not report one.
	//
	// Remaining percent alone cannot distinguish "60% left, three days to
	// reset, spending normally" from "60% left, three days to reset,
	// burning it in six hours". Pace is what makes a spend spike
	// detectable before the budget is actually gone.
	Pace *Pace

	// UpdatedAt is when the source last refreshed this provider.
	UpdatedAt time.Time
}

// Pace describes consumption relative to the window's own clock.
type Pace struct {
	// Stage is the source's own classification, e.g. "farAhead",
	// "ahead", "onTrack", "behind".
	Stage string

	// DeltaPercent is how far ahead of the straight-line pace the
	// provider is, in percentage points. Positive means overspending.
	DeltaPercent float64

	// ExpectedUsedPercent is what a straight-line burn would have
	// consumed by now.
	ExpectedUsedPercent float64

	// WillLastToReset is the source's verdict on whether the current
	// burn rate reaches the window reset. False is the spike signal.
	WillLastToReset bool

	// ExhaustsIn estimates time until the window is empty at the current
	// rate. Zero when the source did not project one.
	ExhaustsIn time.Duration

	// Summary is the source's one-line explanation, kept verbatim so an
	// operator sees the same sentence the meter's own UI shows.
	Summary string

	// Window is the ID of the window the burn rate was measured on, so the
	// reading can end when that window does. Empty when the source's name for
	// it is unknown.
	Window string

	// Others are the provider's burn rates on its other overspent windows, the
	// first to run out first. They take over when this one's window ends.
	Others []*Pace
}

// Overspending reports whether the pace reading indicates consumption
// that outruns the window's reset. A nil Pace is not overspending —
// absence of a reading is never treated as a problem.
func (p *Pace) Overspending() bool {
	if p == nil {
		return false
	}
	return !p.WillLastToReset
}

// Window is one sub-budget within a provider — a single rate-limit or
// quota bucket with its own reset clock.
type Window struct {
	// ID is the source's stable identifier for the window.
	ID string

	// Label is the human-readable name, e.g. "Weekly", "Gemini 5-hour".
	Label string

	// RemainingPercent is 0..100 of the window still available.
	RemainingPercent float64

	// UsedPercent is 0..100 of the window consumed.
	UsedPercent float64

	// ResetAt is when the window refills. Zero when the source did not
	// report one.
	ResetAt time.Time
}

// Age reports how old the snapshot is relative to now. A zero
// GeneratedAt yields a zero age so an undated snapshot is never
// discarded for staleness alone.
func (s *Snapshot) Age(now time.Time) time.Duration {
	if s == nil || s.GeneratedAt.IsZero() {
		return 0
	}
	age := now.Sub(s.GeneratedAt)
	if age < 0 {
		return 0
	}
	return age
}

// Provider returns the reading that binds one family, as of the snapshot's own
// time. Several sources can feed a family, such as the Gemini CLI and
// Antigravity, each with a budget of its own. The second result is false when
// the snapshot does not mention that family at all.
func (s *Snapshot) Provider(family string) (ProviderQuota, bool) {
	if s == nil {
		return ProviderQuota{}, false
	}
	var binding ProviderQuota
	var verdict Decision
	found := false
	for _, p := range s.Providers {
		if p.Family != family {
			continue
		}
		if d := evaluateSource(p, s.GeneratedAt, Policy{MaxSnapshotAge: -1}); !found || d.binds(verdict) {
			binding, verdict, found = p, d, true
		}
	}
	return binding, found
}

// MostConstrained returns the window with the least remaining quota —
// the one that will actually stop the provider. The second result is
// false when the provider reported no windows.
func (p ProviderQuota) MostConstrained() (Window, bool) {
	if len(p.Windows) == 0 {
		return Window{}, false
	}
	worst := p.Windows[0]
	for _, w := range p.Windows[1:] {
		if w.RemainingPercent < worst.RemainingPercent {
			worst = w
		}
	}
	return worst, true
}

// MostConstrainedActive is MostConstrained restricted to windows whose
// reset time has not yet passed.
//
// A window past its own ResetAt no longer reflects the active quota
// period: CodexBar can still report an exhausted window's stale 0%
// alongside a healthy window that has already rolled over, and picking
// the expired one as "most constrained" would open the breaker (and
// refuse admission) on a period that has actually reset. Routing and
// breaker verdicts must derive from this rather than from
// MostConstrained. The second result is false when every window is
// either absent or expired — not "no windows", but "no window that is
// currently binding" — which callers treat the same way: no usable
// reading.
func (p ProviderQuota) MostConstrainedActive(now time.Time) (Window, bool) {
	var worst Window
	found := false
	for _, w := range p.Windows {
		if !w.ResetAt.IsZero() && !now.Before(w.ResetAt) {
			continue
		}
		if !found || w.RemainingPercent < worst.RemainingPercent {
			worst = w
			found = true
		}
	}
	return worst, found
}

// livePace drops each burn rate once the window it was measured on has reset.
// That needn't be the window with the least left. A burn rate that names no
// window in the reading can't be checked, and stays.
func (p ProviderQuota) livePace(now time.Time) *Pace {
	return p.Pace.only(func(rung *Pace) bool {
		w, ok := p.window(rung.Window)
		return !ok || w.ResetAt.IsZero() || now.Before(w.ResetAt)
	})
}

// paceEnded reports whether the burn rate a verdict rests on no longer counts.
func (p ProviderQuota) paceEnded(now time.Time) bool {
	live := p.livePace(now)
	return p.Pace != nil && (live == nil || live.Window != p.Pace.Window)
}

func (p ProviderQuota) window(id string) (Window, bool) {
	i := slices.IndexFunc(p.Windows, func(w Window) bool { return id != "" && w.ID == id })
	if i < 0 {
		return Window{}, false
	}
	return p.Windows[i], true
}

// only returns the burn rates that keep accepts, in the same order.
func (p *Pace) only(keep func(*Pace) bool) *Pace {
	if p == nil {
		return nil
	}
	var kept *Pace
	for _, rung := range append([]*Pace{p}, p.Others...) {
		switch {
		case !keep(rung):
		case kept == nil:
			first := *rung
			first.Others = nil
			kept = &first
		default:
			kept.Others = append(kept.Others, rung)
		}
	}
	return kept
}
