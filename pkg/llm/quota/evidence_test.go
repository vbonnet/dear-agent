package quota_test

import (
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/pkg/llm/quota"
)

func TestPaceRequiresAnExplicitResetForecast(t *testing.T) {
	pace, err := quota.ParseCodexBarPace([]byte(`[
		{"provider":"missing","pace":{"week":{"deltaPercent":90}}},
		{"provider":"null","pace":{"week":{"willLastToReset":null}}},
		{"provider":"mixed","pace":{"day":{"willLastToReset":true},"week":{"deltaPercent":90}}},
		{"provider":"warning","pace":{"week":{"willLastToReset":false}}}
	]`))
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range []string{"missing", "null"} {
		if _, ok := pace[family]; ok {
			t.Errorf("%s: incomplete forecast published as evidence", family)
		}
	}
	if p := pace["mixed"]; p == nil || p.Overspending() {
		t.Error("incomplete forecast displaced the usable window")
	}
	if !pace["warning"].Overspending() {
		t.Error("an explicit negative forecast must still warn")
	}
}

func TestPublishedStateWithRetainedWindows(t *testing.T) {
	now := time.Date(2026, 1, 14, 12, 0, 0, 0, time.UTC)
	stale := readable("openai", window("weekly", 1))
	stale.UpdatedAt = now.Add(-24 * time.Hour)
	stale.Pace = overspending()
	stale.Windows[0].ResetAt = now.Add(24 * time.Hour)
	fresh := readable("gemini", window("weekly", 75))
	fresh.UpdatedAt = now
	fresh.Pace = overspending()
	file := publish(t, now, stale, fresh, readable("empty"))
	state, err := quota.ReadStateFile(file)
	if err != nil {
		t.Fatal(err)
	}

	for _, family := range []string{"openai", "empty"} {
		p, ok := state.Provider(family)
		if !ok || p.RoutingClass != string(quota.ClassUnknown) || p.Readable || p.Overspending || p.PaceSummary != "" || p.ResetsAt != nil || p.Availability == string(quota.AvailabilityOK) || p.BreakerState != string(quota.BreakerClosed) {
			t.Errorf("unknown family %s published a usable verdict: %+v", family, p)
		}
	}
	if p, ok := state.Provider("openai"); !ok || len(p.Windows) != 1 {
		t.Error("the stale raw window must remain available for diagnosis")
	}
	if p, ok := state.Provider("gemini"); !ok || !p.Readable || !p.Overspending || p.RemainingPercent != 75 {
		t.Errorf("unaffected provider lost its usable reading: %+v", p)
	}
}
