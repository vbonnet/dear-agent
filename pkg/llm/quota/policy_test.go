package quota_test

import (
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/pkg/llm/quota"
)

func snapshotAt(generated time.Time, providers ...quota.ProviderQuota) *quota.Snapshot {
	return &quota.Snapshot{Source: "test", GeneratedAt: generated, Providers: providers}
}

func readable(family string, windows ...quota.Window) quota.ProviderQuota {
	return quota.ProviderQuota{
		Family:       family,
		SourceID:     family,
		Availability: quota.AvailabilityOK,
		Windows:      windows,
	}
}

func window(label string, remaining float64) quota.Window {
	return quota.Window{ID: label, Label: label, RemainingPercent: remaining, UsedPercent: 100 - remaining}
}

func TestEvaluateClassifiesAgainstThresholds(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name      string
		remaining float64
		want      quota.Class
	}{
		{name: "plenty left", remaining: 90, want: quota.ClassHealthy},
		{name: "just above the deprioritize floor", remaining: 25.1, want: quota.ClassHealthy},
		{name: "on the deprioritize floor", remaining: 25, want: quota.ClassDeprioritized},
		{name: "below the deprioritize floor", remaining: 10, want: quota.ClassDeprioritized},
		{name: "on the avoid floor", remaining: 5, want: quota.ClassAvoid},
		{name: "spent", remaining: 0, want: quota.ClassAvoid},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			snap := snapshotAt(now, readable("openai", window("Weekly", tc.remaining)))
			got := quota.Evaluate(snap, "openai", now, quota.Policy{})
			if got.Class != tc.want {
				t.Errorf("Class = %q, want %q (reason: %s)", got.Class, tc.want, got.Reason)
			}
			if got.RemainingPercent != tc.remaining {
				t.Errorf("RemainingPercent = %.1f, want %.1f", got.RemainingPercent, tc.remaining)
			}
		})
	}
}

func TestEvaluateUsesMostConstrainedWindow(t *testing.T) {
	now := time.Now()
	snap := snapshotAt(now, readable("openai",
		window("Codex Spark Weekly", 100),
		window("Weekly", 20),
		window("Session", 60),
	))
	got := quota.Evaluate(snap, "openai", now, quota.Policy{})
	if got.RemainingPercent != 20 {
		t.Errorf("RemainingPercent = %.1f, want 20", got.RemainingPercent)
	}
	if got.ConstrainedWindow != "Weekly" {
		t.Errorf("ConstrainedWindow = %q, want Weekly", got.ConstrainedWindow)
	}
	if got.Class != quota.ClassDeprioritized {
		t.Errorf("Class = %q, want deprioritized", got.Class)
	}
}

// A window whose reset time has already passed no longer reflects the
// active quota period. CodexBar can report a stale exhausted window
// alongside a healthy one that has already rolled over; Evaluate must
// pick the active window, not the expired one, or a provider that has
// actually reset gets classified as avoided (codex review on #1218).
func TestEvaluateSkipsExpiredWindow(t *testing.T) {
	now := time.Now()
	snap := snapshotAt(now, readable("openai",
		quota.Window{ID: "daily", Label: "Daily", RemainingPercent: 0, UsedPercent: 100, ResetAt: now.Add(-time.Hour)},
		quota.Window{ID: "weekly", Label: "Weekly", RemainingPercent: 60, UsedPercent: 40, ResetAt: now.Add(6 * 24 * time.Hour)},
	))
	got := quota.Evaluate(snap, "openai", now, quota.Policy{})
	if got.RemainingPercent != 60 {
		t.Errorf("RemainingPercent = %.1f, want 60 (expired window excluded)", got.RemainingPercent)
	}
	if got.ConstrainedWindow != "Weekly" {
		t.Errorf("ConstrainedWindow = %q, want Weekly", got.ConstrainedWindow)
	}
	if got.Class != quota.ClassHealthy {
		t.Errorf("Class = %q, want healthy", got.Class)
	}
}

// When every window is expired, the family has no currently-binding
// reading at all — not the same as reporting zero windows, but callers
// treat it identically: unknown, never avoid.
func TestEvaluateTreatsAllWindowsExpiredAsNoUsableWindow(t *testing.T) {
	now := time.Now()
	snap := snapshotAt(now, readable("openai",
		quota.Window{ID: "daily", Label: "Daily", RemainingPercent: 0, UsedPercent: 100, ResetAt: now.Add(-time.Hour)},
	))
	got := quota.Evaluate(snap, "openai", now, quota.Policy{})
	if got.Class != quota.ClassUnknown {
		t.Errorf("Class = %q, want unknown when every window is expired", got.Class)
	}
	if !strings.Contains(got.Reason, "no usage windows") {
		t.Errorf("Reason = %q, want it to say no usage windows", got.Reason)
	}
}

// The fail-safe contract: every way of not knowing produces ClassUnknown,
// never ClassAvoid. A provider nobody can read must keep routing.
func TestEvaluateNeverAvoidsOnAMissingReading(t *testing.T) {
	now := time.Now()
	tests := []struct {
		name     string
		snapshot *quota.Snapshot
		family   string
		policy   quota.Policy
		wantWord string
	}{
		{
			name:     "no snapshot at all",
			snapshot: nil,
			family:   "openai",
			wantWord: "no quota reading",
		},
		{
			name:     "family absent from the snapshot",
			snapshot: snapshotAt(now, readable("openai", window("Weekly", 50))),
			family:   "anthropic",
			wantWord: "no quota reading for family",
		},
		{
			name: "credentials missing",
			snapshot: snapshotAt(now, quota.ProviderQuota{
				Family:       "anthropic",
				Availability: quota.AvailabilityAuthRequired,
				Note:         "No Claude session key found in browser cookies.",
			}),
			family:   "anthropic",
			wantWord: "credentials needed",
		},
		{
			name: "provider switched off",
			snapshot: snapshotAt(now, quota.ProviderQuota{
				Family:       "gemini",
				Availability: quota.AvailabilityDisabled,
			}),
			family:   "gemini",
			wantWord: "disabled",
		},
		{
			name:     "reading past its max age",
			snapshot: snapshotAt(now.Add(-time.Hour), readable("openai", window("Weekly", 1))),
			family:   "openai",
			policy:   quota.Policy{MaxSnapshotAge: time.Minute},
			wantWord: "old",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := quota.Evaluate(tc.snapshot, tc.family, now, tc.policy)
			if got.Class != quota.ClassUnknown {
				t.Errorf("Class = %q, want unknown", got.Class)
			}
			if got.Known() {
				t.Error("Known() must be false without a usable reading")
			}
			if !strings.Contains(got.Reason, tc.wantWord) {
				t.Errorf("Reason = %q, want it to mention %q", got.Reason, tc.wantWord)
			}
		})
	}
}

// The acceptance criterion the meter exists for: an operator reading the
// output can tell a sign-in problem from a spent budget.
func TestEvaluateDistinguishesAuthFailureFromExhaustion(t *testing.T) {
	now := time.Now()
	authFailed := quota.Evaluate(snapshotAt(now, quota.ProviderQuota{
		Family:       "anthropic",
		Availability: quota.AvailabilityAuthRequired,
		Note:         "No Claude session key found in browser cookies.",
	}), "anthropic", now, quota.Policy{})
	exhausted := quota.Evaluate(snapshotAt(now,
		readable("openai", window("Weekly", 0))), "openai", now, quota.Policy{})

	if authFailed.Availability != quota.AvailabilityAuthRequired {
		t.Errorf("auth failure Availability = %q", authFailed.Availability)
	}
	if authFailed.Class == exhausted.Class {
		t.Errorf("auth failure and exhaustion share class %q", authFailed.Class)
	}
	if !strings.Contains(authFailed.Reason, "not exhaustion") {
		t.Errorf("auth failure reason must say it is not exhaustion, got %q", authFailed.Reason)
	}
	if exhausted.Class != quota.ClassAvoid {
		t.Errorf("exhausted Class = %q, want avoid", exhausted.Class)
	}
}

func TestEvaluateStaleFlag(t *testing.T) {
	now := time.Now()
	got := quota.Evaluate(snapshotAt(now.Add(-2*time.Hour), readable("openai", window("Weekly", 50))),
		"openai", now, quota.Policy{MaxSnapshotAge: time.Minute})
	if !got.Stale {
		t.Error("want Stale on a reading past its max age")
	}
}

func TestEvaluateNegativeMaxAgeAcceptsAnyAge(t *testing.T) {
	now := time.Now()
	got := quota.Evaluate(snapshotAt(now.Add(-30*24*time.Hour), readable("openai", window("Weekly", 50))),
		"openai", now, quota.Policy{MaxSnapshotAge: -1})
	if got.Class != quota.ClassHealthy {
		t.Errorf("Class = %q, want healthy when staleness is disabled", got.Class)
	}
}

// TestEvaluateUndatedSnapshotIsStale guards against a missing/unparseable
// generatedAt reading as fresh: its age cannot be established, so it must
// be treated as stale (unknown) rather than allowed to route indefinitely
// (codex review on #1218; this inverts the package's prior assumption).
func TestEvaluateUndatedSnapshotIsStale(t *testing.T) {
	now := time.Now()
	got := quota.Evaluate(snapshotAt(time.Time{}, readable("openai", window("Weekly", 50))),
		"openai", now, quota.Policy{MaxSnapshotAge: time.Minute})
	if got.Class != quota.ClassUnknown || !got.Stale {
		t.Errorf("Class = %q Stale=%t, want unknown+stale for an undated reading", got.Class, got.Stale)
	}
}

// TestEvaluateUndatedSnapshotIgnoredWhenMaxAgeDisabled confirms an undated
// snapshot is still usable when the operator has explicitly disabled the
// freshness gate (MaxSnapshotAge <= 0 means "accept any age").
func TestEvaluateUndatedSnapshotIgnoredWhenMaxAgeDisabled(t *testing.T) {
	now := time.Now()
	got := quota.Evaluate(snapshotAt(time.Time{}, readable("openai", window("Weekly", 50))),
		"openai", now, quota.Policy{MaxSnapshotAge: -1})
	if got.Class != quota.ClassHealthy {
		t.Errorf("Class = %q, want healthy when the freshness gate is disabled", got.Class)
	}
}

func TestBandOrdersByHeadroom(t *testing.T) {
	now := time.Now()
	band := func(remaining float64) int {
		snap := snapshotAt(now, readable("openai", window("Weekly", remaining)))
		return quota.Band(quota.Evaluate(snap, "openai", now, quota.Policy{}))
	}
	if got := band(99); got != 0 {
		t.Errorf("band(99) = %d, want 0", got)
	}
	if got := band(60); got != 1 {
		t.Errorf("band(60) = %d, want 1", got)
	}
	if got := band(30); got != 2 {
		t.Errorf("band(30) = %d, want 2", got)
	}
	if got := band(20); got != 3 {
		t.Errorf("band(20) = %d, want 3", got)
	}
	if got := band(1); got != 4 {
		t.Errorf("band(1) = %d, want 4", got)
	}
}

func TestBandPutsUnknownFirstSoRoutingIsUnchanged(t *testing.T) {
	if got := quota.Band(quota.Decision{Class: quota.ClassUnknown}); got != 0 {
		t.Errorf("Band(unknown) = %d, want 0", got)
	}
}

func TestBandHonoursTunedThresholdsOverQuartiles(t *testing.T) {
	now := time.Now()
	// 60% left sits in quartile band 1, but an operator who set the
	// deprioritize floor at 70% asked for a demotion.
	snap := snapshotAt(now, readable("openai", window("Weekly", 60)))
	decision := quota.Evaluate(snap, "openai", now, quota.Policy{DeprioritizeBelowRemainingPercent: 70})
	if decision.Class != quota.ClassDeprioritized {
		t.Fatalf("Class = %q, want deprioritized", decision.Class)
	}
	if got := quota.Band(decision); got != 3 {
		t.Errorf("Band = %d, want 3", got)
	}
}

// CodexBar keeps a provider's last windows when its refresh fails. The
// published file must not offer those as a reading: the spawn gate looks at
// Readable, and would report a stale plan as checked.
func TestBuildStateMarksACarriedOverReadingUnreadable(t *testing.T) {
	now := time.Now()
	stale := readable("anthropic", quota.Window{ID: "weekly", Label: "Weekly", RemainingPercent: 60, UsedPercent: 40})
	stale.UpdatedAt = now.Add(-time.Hour)
	fresh := readable("openai", quota.Window{ID: "weekly", Label: "Weekly", RemainingPercent: 60, UsedPercent: 40})
	fresh.UpdatedAt = now
	snap := snapshotAt(now, stale, fresh)
	meter := quota.New(quota.Options{Reader: &stubReader{snapshot: snap}, RefreshInterval: -1, Now: func() time.Time { return now }})
	if _, err := meter.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	state := quota.BuildState(snap, meter, quota.NewBreaker(meter, quota.BreakerPolicy{}), now)
	for family, want := range map[string]bool{"anthropic": false, "openai": true} {
		p, ok := state.Provider(family)
		if !ok || p.Readable != want {
			t.Errorf("%s: found %t, readable %t, want readable %t (%s)", family, ok, p.Readable, want, p.Reason)
		}
	}
	if p, _ := state.Provider("anthropic"); p.Availability != string(quota.AvailabilityUnavailable) {
		t.Errorf("stale plan published as %q", p.Availability)
	}
}

// A plan nobody could read has windows worth keeping for diagnosis, but no
// verdict. A burn-rate warning or a reset time beside it would read as one.
func TestBuildStatePublishesNoWarningForAnUnreadablePlan(t *testing.T) {
	now := time.Now()
	stale := readable("openai", quota.Window{ID: "weekly", Label: "Weekly", RemainingPercent: 5, UsedPercent: 95, ResetAt: now.Add(time.Hour)})
	stale.UpdatedAt = now.Add(-time.Hour)
	stale.Pace = &quota.Pace{DeltaPercent: 40, Summary: "runs out in 10m", Window: "weekly"}
	fresh := stale
	fresh.Family, fresh.UpdatedAt = "anthropic", now
	snap := snapshotAt(now, stale, fresh)
	meter := quota.New(quota.Options{Reader: &stubReader{snapshot: snap}, RefreshInterval: -1, Now: func() time.Time { return now }})
	if _, err := meter.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	state := quota.BuildState(snap, meter, quota.NewBreaker(meter, quota.BreakerPolicy{}), now)

	p, _ := state.Provider("openai")
	if p.Readable || p.Overspending || p.PaceSummary != "" || p.PaceWindow != "" || p.ResetsAt != nil {
		t.Errorf("unreadable plan published a warning or a reset: %+v", p)
	}
	if len(p.Windows) != 1 {
		t.Errorf("unreadable plan lost its windows: %+v", p)
	}
	if p, _ = state.Provider("anthropic"); !p.Readable || !p.Overspending || p.PaceSummary == "" || p.ResetsAt == nil {
		t.Errorf("readable plan lost its warning or its reset: %+v", p)
	}
}

// CodexBar can hand over a session that has reset since it was sampled. The
// session's burn rate is over too, and must not open the breaker for the week.
func TestBuildStateIgnoresTheBurnRateOfAWindowThatHasReset(t *testing.T) {
	now := time.Now()
	for reset, burning := range map[time.Duration]bool{0: false, time.Hour: true} {
		p := readable("openai",
			quota.Window{ID: "session", Label: "Session", RemainingPercent: 50, UsedPercent: 50, ResetAt: now.Add(reset)},
			quota.Window{ID: "weekly", Label: "Weekly", RemainingPercent: 18, UsedPercent: 82, ResetAt: now.Add(72 * time.Hour)})
		p.UpdatedAt, p.Pace = now, &quota.Pace{DeltaPercent: 40, Summary: "runs out in 10m", Window: "session"}
		snap := snapshotAt(now, p)
		meter := quota.New(quota.Options{Reader: &stubReader{snapshot: snap}, RefreshInterval: -1, Now: func() time.Time { return now }})
		if _, err := meter.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		got, _ := quota.BuildState(snap, meter, quota.NewBreaker(meter, quota.BreakerPolicy{}), now).Provider("openai")
		if (got.BreakerState == string(quota.BreakerOpen)) != burning || got.Overspending != burning || (got.PaceSummary != "") != burning {
			t.Errorf("session resets in %s: %+v", reset, got)
		}
	}
}
