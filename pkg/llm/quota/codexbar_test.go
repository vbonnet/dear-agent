package quota_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/pkg/llm/quota"
)

// liveFixture is a real `codexbar dashboard --identity redacted` capture
// from a host running CodexBar 0.49.2, trimmed to the fields this parser
// reads. It is the regression anchor for the schema: if CodexBar changes
// field names, this test fails rather than the router silently deciding
// every provider is unreadable.
func liveFixture(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "codexbar-dashboard-live.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return data
}

func TestParseCodexBarDashboardLiveCapture(t *testing.T) {
	snapshot, err := quota.ParseCodexBarDashboard(liveFixture(t), nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	if snapshot.Source != "codexbar" {
		t.Errorf("Source = %q, want codexbar", snapshot.Source)
	}
	if snapshot.SourceVersion != "0.49.2" {
		t.Errorf("SourceVersion = %q, want 0.49.2", snapshot.SourceVersion)
	}
	if want := time.Date(2026, 8, 11, 20, 43, 2, 0, time.UTC); !snapshot.GeneratedAt.Equal(want) {
		t.Errorf("GeneratedAt = %v, want %v", snapshot.GeneratedAt, want)
	}
	if want := 180 * time.Second; snapshot.StaleAfter != want {
		t.Errorf("StaleAfter = %v, want %v", snapshot.StaleAfter, want)
	}
	// Three sources, one of which reports two budgets.
	if len(snapshot.Providers) != 4 {
		t.Fatalf("got %d providers, want 4", len(snapshot.Providers))
	}
}

func TestParseCodexBarDashboardMapsSourceIDsToFamilies(t *testing.T) {
	snapshot, err := quota.ParseCodexBarDashboard(liveFixture(t), nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	tests := []struct {
		family   string
		sourceID string
	}{
		{family: "anthropic", sourceID: "claude"},
		{family: "openai", sourceID: "codex"},
		{family: "gemini", sourceID: "antigravity"},
	}
	for _, tc := range tests {
		t.Run(tc.family, func(t *testing.T) {
			got, ok := snapshot.Provider(tc.family)
			if !ok {
				t.Fatalf("family %q missing from snapshot", tc.family)
			}
			if got.SourceID != tc.sourceID {
				t.Errorf("SourceID = %q, want %q", got.SourceID, tc.sourceID)
			}
		})
	}
}

// TestParseCodexBarDashboardExcludesForeignWindowsFromGeminiFamily guards
// against Antigravity's "Claude/GPT" third-party-proxy sub-budgets, bucketed
// under the "gemini" family alongside genuine Gemini windows, dragging down
// (or propping up) MostConstrained() for a Gemini candidate. The live
// dashboard capture in testdata reproduces this mix (codex review on #1218).
func TestParseCodexBarDashboardExcludesForeignWindowsFromGeminiFamily(t *testing.T) {
	snapshot, err := quota.ParseCodexBarDashboard(liveFixture(t), nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	gemini, ok := snapshot.Provider("gemini")
	if !ok {
		t.Fatal("gemini missing")
	}
	for _, w := range gemini.Windows {
		lower := strings.ToLower(w.Label)
		if strings.Contains(lower, "claude") || strings.Contains(lower, "gpt") {
			t.Errorf("gemini family retained a foreign window: %+v", w)
		}
	}
	worst, ok := gemini.MostConstrained()
	if !ok {
		t.Fatal("MostConstrained reported no windows")
	}
	if strings.Contains(strings.ToLower(worst.Label), "claude") || strings.Contains(strings.ToLower(worst.Label), "gpt") {
		t.Errorf("MostConstrained picked a foreign window: %+v", worst)
	}
}

func TestDashboardKeepsPartnerWindowEvidenceSeparate(t *testing.T) {
	for _, tc := range []struct {
		name, source, note string
		readable           bool
	}{
		{"only a partner window", `"enabled":true`, "", true},
		{"flag omitted", `"name":"Antigravity"`, "", true},
		{"partial failure", `"enabled":true,"error":{"message":"cost refresh timed out"}`, "cost refresh timed out", true},
		{"source error with a usable window", `"enabled":true,"error":{"message":"Not logged in to Gemini."}`, "Not logged in to Gemini.", true},
		{"disabled with cached windows", `"enabled":false`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := `{"schemaVersion":1,"providers":[{"id":"antigravity",` + tc.source + `,
				"windows":[{"kind":"weekly","label":"Claude/GPT weekly","remainingPercent":0}]}]}`
			s, err := quota.ParseCodexBarDashboard([]byte(data), nil)
			if err != nil {
				t.Fatal(err)
			}
			if own, ok := s.Provider("gemini"); !ok || own.Availability.Known() {
				t.Errorf("partner window credited to Gemini: %+v", own)
			}
			p, ok := s.Provider(quota.PartnerFamily)
			if !tc.readable {
				if !ok || p.Availability != quota.AvailabilityDisabled || len(p.Windows) != 1 {
					t.Errorf("disabled source should retain its window only for diagnosis: %+v", p)
				}
				return
			}
			if !ok || !p.Availability.Known() || len(p.Windows) != 1 || p.Note != tc.note {
				t.Errorf("want a readable partner with note %q, got %+v", tc.note, p)
			}
		})
	}
}

func TestDisabledSourceCannotExhaustEitherBudget(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	data := fmt.Sprintf(`{"schemaVersion":1,"generatedAt":%q,"providers":[
		{"id":"antigravity","enabled":false,"windows":[
			{"kind":"session","label":"Gemini","remainingPercent":0},
			{"kind":"weekly","label":"Claude/GPT","remainingPercent":0}]}]}`, now.Format(time.RFC3339))
	s, err := quota.ParseCodexBarDashboard([]byte(data), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range []string{"gemini", quota.PartnerFamily} {
		d := quota.Evaluate(s, family, now, quota.Policy{})
		if d.Known() || d.Availability != quota.AvailabilityDisabled {
			t.Errorf("disabled %s affected routing: %+v", family, d)
		}
	}
}

func TestSourceStatusOutranksCachedSampleAge(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, offset := range []time.Duration{-time.Hour, time.Hour} {
		t.Run(offset.String(), func(t *testing.T) {
			data := fmt.Sprintf(`{"schemaVersion":1,"generatedAt":%[1]q,"providers":[
				{"id":"antigravity","enabled":false,"updatedAt":%[2]q,"windows":[
					{"kind":"session","label":"Gemini","remainingPercent":0},
					{"kind":"weekly","label":"Claude/GPT","remainingPercent":0}]},
				{"id":"claude","updatedAt":%[2]q,"error":{"message":"Not logged in"}},
				{"id":"codex","updatedAt":%[2]q,"windows":[{"kind":"session","remainingPercent":0}]}]}`,
				now.Format(time.RFC3339), now.Add(offset).Format(time.RFC3339))
			s, err := quota.ParseCodexBarDashboard([]byte(data), nil)
			if err != nil {
				t.Fatal(err)
			}
			meter := quota.New(quota.Options{Reader: quota.CodexBarReader{}, Now: func() time.Time { return now }})
			state := quota.BuildState(s, meter, quota.NewBreaker(meter, quota.BreakerPolicy{}), now)
			ageReason := "future"
			if offset < 0 {
				ageReason = "old"
			}
			for _, tc := range []struct {
				family string
				want   quota.Availability
				reason string
				stale  bool
			}{
				{"gemini", quota.AvailabilityDisabled, "disabled", false},
				{quota.PartnerFamily, quota.AvailabilityDisabled, "disabled", false},
				{"anthropic", quota.AvailabilityAuthRequired, "credentials", false},
				{"openai", quota.AvailabilityUnavailable, ageReason, offset < 0},
			} {
				d := quota.Evaluate(s, tc.family, now, quota.Policy{})
				if d.Stale != tc.stale {
					t.Errorf("%s stale = %t, want %t", tc.family, d.Stale, tc.stale)
				}
				if d.Known() || d.Availability != tc.want || !strings.Contains(d.Reason, tc.reason) {
					t.Errorf("decision for %s: got %s (%s), want %s and no routing advice", tc.family, d.Availability, d.Reason, tc.want)
				}
				p, ok := state.Provider(tc.family)
				if !ok || p.Readable || p.Availability != string(tc.want) || !strings.Contains(p.Reason, tc.reason) {
					t.Errorf("published %s: got %s (%s), want %s and no usable reading", tc.family, p.Availability, p.Reason, tc.want)
				}
			}
		})
	}
}

// Antigravity's Claude and GPT models draw on a budget of their own, so it is a
// plan of its own. Either one can be empty while the other has room.
func TestParseCodexBarDashboardKeepsThePartnerBudgetApart(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct{ gemini, partner float64 }{{0, 70}, {70, 0}} {
		dashboard := fmt.Sprintf(`{"schemaVersion":1,"generatedAt":%[1]q,"host":{"codexBarVersion":"0.45.2"},"providers":[
			{"id":"antigravity","enabled":true,"updatedAt":%[1]q,"windows":[
				{"kind":"session","label":"Gemini Models","remainingPercent":%[2]v},{"kind":"weekly","label":"Claude/GPT weekly","remainingPercent":%[3]v}]}]}`,
			now.Format(time.RFC3339), tc.gemini, tc.partner)
		usage := `[{"provider":"antigravity","pace":{
			"primary":{"deltaPercent":40,"willLastToReset":false},"secondary":{"deltaPercent":50,"willLastToReset":false},"tertiary":{"deltaPercent":30,"willLastToReset":false}}}]`
		reader := quota.CodexBarReader{Runner: &fakeRunner{out: []byte(dashboard), paceOut: []byte(usage)}}
		snapshot, err := reader.Read(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for family, want := range map[string]float64{"gemini": tc.gemini, quota.PartnerFamily: tc.partner} {
			p, ok := snapshot.Provider(family)
			if !ok || len(p.Windows) != 1 || p.Windows[0].RemainingPercent != want || p.SourceID != "antigravity" || !p.UpdatedAt.Equal(now) {
				t.Errorf("%s: want one window at %v%%, got %+v", family, want, p)
			}
			// A burn rate goes with the budget that has its window. One on a
			// window nobody lists stays with the plan's own.
			var burning []string
			if p.Pace != nil {
				for _, pace := range append([]*quota.Pace{p.Pace}, p.Pace.Others...) {
					burning = append(burning, pace.Window)
				}
			}
			if want := map[string][]string{"gemini": {"session", ""}, quota.PartnerFamily: {"weekly"}}[family]; !slices.Equal(burning, want) {
				t.Errorf("%s: burn rates on %q, want %q", family, burning, want)
			}
		}
	}
	snapshot, err := quota.ParseCodexBarDashboard(liveFixture(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := snapshot.Provider(quota.PartnerFamily); len(p.Windows) != 3 {
		t.Errorf("live capture: %+v", p)
	}
}

func TestParseCodexBarDashboardReadsSubBudgets(t *testing.T) {
	snapshot, err := quota.ParseCodexBarDashboard(liveFixture(t), nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	openai, ok := snapshot.Provider("openai")
	if !ok {
		t.Fatal("openai missing")
	}
	if len(openai.Windows) != 2 {
		t.Fatalf("got %d windows, want 2", len(openai.Windows))
	}
	worst, ok := openai.MostConstrained()
	if !ok {
		t.Fatal("MostConstrained reported no windows")
	}
	if worst.Label != "Weekly" {
		t.Errorf("binding window = %q, want Weekly", worst.Label)
	}
	if worst.RemainingPercent != 48 || worst.UsedPercent != 52 {
		t.Errorf("Weekly = %.1f%% remaining / %.1f%% used, want 48/52",
			worst.RemainingPercent, worst.UsedPercent)
	}
	if worst.ResetAt.IsZero() {
		t.Error("binding window has no reset time")
	}
}

func TestParseCodexBarDashboardWindowsOutrankPartialError(t *testing.T) {
	// The live capture has codex reporting "cost refresh timed out"
	// alongside good rate-limit windows. A partial failure must not
	// discard a usable remaining-quota reading.
	snapshot, err := quota.ParseCodexBarDashboard(liveFixture(t), nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	openai, ok := snapshot.Provider("openai")
	if !ok {
		t.Fatal("openai missing")
	}
	if openai.Availability != quota.AvailabilityOK {
		t.Errorf("Availability = %q, want ok", openai.Availability)
	}
	if openai.Note == "" {
		t.Error("partial-failure note was dropped")
	}
}

func TestParseCodexBarDashboardClassifiesAuthFailure(t *testing.T) {
	snapshot, err := quota.ParseCodexBarDashboard(liveFixture(t), nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	anthropic, ok := snapshot.Provider("anthropic")
	if !ok {
		t.Fatal("anthropic missing")
	}
	if anthropic.Availability != quota.AvailabilityAuthRequired {
		t.Fatalf("Availability = %q, want auth_required", anthropic.Availability)
	}
	if anthropic.Availability.Known() {
		t.Error("an auth failure must not count as a usable reading")
	}
	if len(anthropic.Windows) != 0 {
		t.Errorf("got %d windows for an unreadable provider, want 0", len(anthropic.Windows))
	}
}

func TestParseCodexBarDashboardClassification(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		want    quota.Availability
	}{
		{
			name:    "disabled provider",
			payload: `{"schemaVersion":1,"providers":[{"id":"claude","enabled":false,"windows":[]}]}`,
			want:    quota.AvailabilityDisabled,
		},
		{
			name:    "oauth token missing is an auth failure",
			payload: `{"schemaVersion":1,"providers":[{"id":"claude","enabled":true,"windows":[],"error":{"message":"Claude OAuth access token missing. Run ` + "`claude`" + ` to authenticate."}}]}`,
			want:    quota.AvailabilityAuthRequired,
		},
		{
			name:    "not logged in is an auth failure",
			payload: `{"schemaVersion":1,"providers":[{"id":"gemini","enabled":true,"windows":[],"error":{"message":"Not logged in to Gemini. Run 'gemini' in Terminal to authenticate."}}]}`,
			want:    quota.AvailabilityAuthRequired,
		},
		{
			name:    "unsupported provider is merely unavailable",
			payload: `{"schemaVersion":1,"providers":[{"id":"openai","enabled":true,"windows":[],"error":{"message":"No available fetch strategy for openai."}}]}`,
			want:    quota.AvailabilityUnavailable,
		},
		{
			name:    "silence is unavailable",
			payload: `{"schemaVersion":1,"providers":[{"id":"codex","enabled":true,"windows":[]}]}`,
			want:    quota.AvailabilityUnavailable,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			snapshot, err := quota.ParseCodexBarDashboard([]byte(tc.payload), nil)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if len(snapshot.Providers) != 1 {
				t.Fatalf("got %d providers, want 1", len(snapshot.Providers))
			}
			if got := snapshot.Providers[0].Availability; got != tc.want {
				t.Errorf("Availability = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseCodexBarDashboardPrefersReadableSourceForFamily(t *testing.T) {
	// gemini and antigravity both map to the gemini family. When the
	// Gemini CLI is signed out and Antigravity holds the subscription,
	// the readable one must win.
	payload := `{"schemaVersion":1,"providers":[
	  {"id":"gemini","enabled":true,"windows":[],"error":{"message":"Not logged in to Gemini."}},
	  {"id":"antigravity","enabled":true,"windows":[{"kind":"session","label":"Gemini Models","remainingPercent":80,"usedPercent":20}]}
	]}`
	snapshot, err := quota.ParseCodexBarDashboard([]byte(payload), nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	gemini, ok := snapshot.Provider("gemini")
	if !ok {
		t.Fatal("gemini family missing")
	}
	if gemini.SourceID != "antigravity" {
		t.Errorf("SourceID = %q, want antigravity", gemini.SourceID)
	}
	if gemini.Availability != quota.AvailabilityOK {
		t.Errorf("Availability = %q, want ok", gemini.Availability)
	}
}

func TestParseCodexBarDashboardTakesMostConstrainedWhenBothSourcesReadable(t *testing.T) {
	payload := `{"schemaVersion":1,"providers":[
	  {"id":"gemini","enabled":true,"windows":[{"kind":"weekly","label":"Gemini weekly","remainingPercent":90,"usedPercent":10}]},
	  {"id":"antigravity","enabled":true,"windows":[{"kind":"weekly","label":"Antigravity weekly","remainingPercent":12,"usedPercent":88}]}
	]}`
	snapshot, err := quota.ParseCodexBarDashboard([]byte(payload), nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	gemini, _ := snapshot.Provider("gemini")
	worst, ok := gemini.MostConstrained()
	if !ok {
		t.Fatal("no windows")
	}
	if worst.RemainingPercent != 12 {
		t.Errorf("RemainingPercent = %.1f, want 12 (the tighter of the two sources)", worst.RemainingPercent)
	}
}

// An exhausted window that has already reset says nothing about the period that
// is running, so its source must not bind the family on the strength of it
// (codex review on #1218, fourth pass).
func TestExpiredWindowsDoNotDecideWhichSourceBinds(t *testing.T) {
	payload := `{"schemaVersion":1,"generatedAt":"2026-01-01T00:00:00Z","providers":[
	  {"id":"gemini","enabled":true,"windows":[
	    {"kind":"daily","label":"Gemini daily","remainingPercent":0,"usedPercent":100,"resetAt":"2025-12-31T00:00:00Z"},
	    {"kind":"weekly","label":"Gemini weekly","remainingPercent":80,"usedPercent":20,"resetAt":"2026-01-08T00:00:00Z"}
	  ]},
	  {"id":"antigravity","enabled":true,"windows":[
	    {"kind":"weekly","label":"Antigravity weekly","remainingPercent":10,"usedPercent":90,"resetAt":"2026-01-08T00:00:00Z"}
	  ]}
	]}`
	snapshot, err := quota.ParseCodexBarDashboard([]byte(payload), nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	gemini, ok := snapshot.Provider("gemini")
	if !ok {
		t.Fatal("no gemini entry")
	}
	worst, ok := gemini.MostConstrainedActive(snapshot.GeneratedAt)
	if !ok {
		t.Fatal("no active windows")
	}
	if worst.RemainingPercent != 10 {
		t.Errorf("RemainingPercent = %.1f, want 10 (antigravity's active reading, not gemini's expired 0%%"+
			" or its own active 80%%)", worst.RemainingPercent)
	}
}

// Both sources bind the family, so when the tighter one's window resets the
// other one's limit is what counts (codex review on #1720).
func TestTheOtherSourcesLimitCountsAfterAReset(t *testing.T) {
	payload := `{"schemaVersion":1,"generatedAt":"2026-01-01T00:00:00Z","providers":[
	  {"id":"gemini","enabled":true,"updatedAt":"2026-01-01T00:00:00Z","windows":[
	    {"kind":"daily","label":"Gemini daily","remainingPercent":0,"usedPercent":100,"resetAt":"2026-01-01T00:01:00Z"},
	    {"kind":"weekly","label":"Gemini weekly","remainingPercent":80,"usedPercent":20,"resetAt":"2026-01-08T00:00:00Z"}
	  ]},
	  {"id":"antigravity","enabled":true,"updatedAt":"2025-12-31T23:58:00Z","windows":[
	    {"kind":"weekly","label":"weekly","remainingPercent":10,"usedPercent":90,"resetAt":"2026-01-08T00:00:00Z"}
	  ]}
	]}`
	snapshot, err := quota.ParseCodexBarDashboard([]byte(payload), nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	for after, want := range map[time.Duration]float64{0: 0, 2 * time.Minute: 10} {
		if d := quota.Evaluate(snapshot, "gemini", snapshot.GeneratedAt.Add(after), quota.Policy{}); !d.Known() || d.RemainingPercent != want {
			t.Errorf("after %s: %+v, want %.0f%%", after, d, want)
		}
	}
}

// A source CodexBar failed to refresh keeps its last windows. Its old 0% must
// not stand in for the source that did answer, unless the caller's own policy
// accepts readings that old.
func TestParseCodexBarDashboardPrefersTheSourceThatIsUpToDate(t *testing.T) {
	payload := `{"schemaVersion":1,"generatedAt":"2026-01-01T12:00:00Z","providers":[
	  {"id":"gemini","enabled":true,"updatedAt":"2026-01-01T09:00:00Z","windows":[{"kind":"daily","label":"Gemini daily","remainingPercent":0,"usedPercent":100}]},
	  {"id":"antigravity","enabled":true,"updatedAt":"2026-01-01T12:00:00Z","windows":[{"kind":"weekly","label":"weekly","remainingPercent":40,"usedPercent":60}]}
	]}`
	snapshot, err := quota.ParseCodexBarDashboard([]byte(payload), nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	for maxAge, want := range map[time.Duration]float64{0: 40, 4 * time.Hour: 0, -1: 0} {
		if d := quota.Evaluate(snapshot, "gemini", snapshot.GeneratedAt, quota.Policy{MaxSnapshotAge: maxAge}); !d.Known() || d.RemainingPercent != want {
			t.Errorf("max age %s: %+v, want %.0f%%", maxAge, d, want)
		}
	}
}

// Vertex AI makes three sources for one family. The freshest must not make an
// old one look new, whatever order CodexBar lists them in.
func TestEachSourceKeepsItsOwnSampleTime(t *testing.T) {
	sources := []string{
		`{"id":"gemini","enabled":true,"updatedAt":"2026-01-01T09:00:00Z","windows":[{"kind":"daily","label":"Gemini daily","remainingPercent":0,"usedPercent":100}]}`,
		`{"id":"antigravity","enabled":true,"updatedAt":"2026-01-01T12:00:00Z","windows":[{"kind":"weekly","label":"weekly","remainingPercent":40,"usedPercent":60}]}`,
		`{"id":"vertexai","enabled":true,"updatedAt":"2026-01-01T12:00:00Z","windows":[{"kind":"weekly","label":"weekly","remainingPercent":80,"usedPercent":20}]}`,
	}
	for _, order := range [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
		payload := fmt.Sprintf(`{"schemaVersion":1,"generatedAt":"2026-01-01T12:00:00Z","providers":[%s,%s,%s]}`, sources[order[0]], sources[order[1]], sources[order[2]])
		snapshot, err := quota.ParseCodexBarDashboard([]byte(payload), nil)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if d := quota.Evaluate(snapshot, "gemini", snapshot.GeneratedAt, quota.Policy{}); !d.Known() || d.RemainingPercent != 40 {
			t.Errorf("order %v: %+v, want antigravity's 40%%", order, d)
		}
	}
}

// One source with no sample time, or an impossible one, must not spoil the date
// of the source beside it (review on #1720).
func TestParseCodexBarDashboardDatesAFamilyByItsUsableSource(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	const (
		undated = `{"id":"codex","enabled":true,"windows":[{"kind":"weekly","label":"weekly","remainingPercent":30,"usedPercent":70}]}`
		old     = `{"id":"openai","enabled":true,"updatedAt":"2026-01-01T09:00:00Z","windows":[{"kind":"weekly","label":"weekly","remainingPercent":0,"usedPercent":100}]}`
		fresh   = `{"id":"codex","enabled":true,"updatedAt":"2026-01-01T12:00:00Z","windows":[{"kind":"weekly","label":"weekly","remainingPercent":20,"usedPercent":80}]}`
		future  = `{"id":"openai","enabled":true,"updatedAt":"2026-01-01T13:00:00Z","windows":[{"kind":"weekly","label":"weekly","remainingPercent":0,"usedPercent":100}]}`
	)
	for name, tc := range map[string]struct {
		first, second string
		want          float64
	}{
		"undated, then old":  {undated, old, 30},
		"old, then undated":  {old, undated, 30},
		"fresh, then future": {fresh, future, 20},
		"future, then fresh": {future, fresh, 20},
	} {
		t.Run(name, func(t *testing.T) {
			snapshot, err := quota.ParseCodexBarDashboard(fmt.Appendf(nil, `{"schemaVersion":1,"generatedAt":"2026-01-01T12:00:00Z","providers":[%s,%s]}`, tc.first, tc.second), nil)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			meter := quota.New(quota.Options{Reader: &stubReader{snapshot: snapshot}, RefreshInterval: -1, Now: func() time.Time { return now }})
			if _, err := meter.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			state := quota.BuildState(snapshot, meter, quota.NewBreaker(meter, quota.BreakerPolicy{}), now)
			p, _ := state.Provider("openai")
			if !p.Readable || p.RemainingPercent != tc.want || !p.UpdatedAt.Equal(now) {
				t.Errorf("published %.0f%%, readable %t, dated %s (%s), want %.0f%% dated %s", p.RemainingPercent, p.Readable, p.UpdatedAt, p.Reason, tc.want, now)
			}
		})
	}
}

func TestParseCodexBarDashboardKeepsUnmappedProviderUnderItsOwnID(t *testing.T) {
	payload := `{"schemaVersion":1,"providers":[{"id":"NewVendor","enabled":true,"windows":[{"kind":"weekly","remainingPercent":40,"usedPercent":60}]}]}`
	snapshot, err := quota.ParseCodexBarDashboard([]byte(payload), nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, ok := snapshot.Provider("newvendor"); !ok {
		t.Errorf("unmapped provider vanished; families = %+v", snapshot.Providers)
	}
}

func TestParseCodexBarDashboardHonoursCustomAliases(t *testing.T) {
	payload := `{"schemaVersion":1,"providers":[{"id":"zai","enabled":true,"windows":[{"kind":"weekly","remainingPercent":40,"usedPercent":60}]}]}`
	snapshot, err := quota.ParseCodexBarDashboard([]byte(payload), map[string]string{"zai": "openrouter"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, ok := snapshot.Provider("openrouter"); !ok {
		t.Errorf("alias not applied; families = %+v", snapshot.Providers)
	}
}

func TestParseCodexBarDashboardRejectsUnsupportedSchema(t *testing.T) {
	_, err := quota.ParseCodexBarDashboard([]byte(`{"schemaVersion":2,"providers":[]}`), nil)
	if err == nil {
		t.Fatal("want an error for an unsupported schema version")
	}
}

func TestParseCodexBarDashboardToleratesUnparseableTimestamps(t *testing.T) {
	// A window with a usable percentage and a broken clock is still
	// worth routing on; the whole read must not fail.
	payload := `{"schemaVersion":1,"generatedAt":"not-a-time","providers":[
	  {"id":"codex","enabled":true,"windows":[{"kind":"weekly","remainingPercent":30,"usedPercent":70,"resetAt":"tomorrow"}]}
	]}`
	snapshot, err := quota.ParseCodexBarDashboard([]byte(payload), nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	openai, ok := snapshot.Provider("openai")
	if !ok {
		t.Fatal("openai missing")
	}
	if openai.Availability != quota.AvailabilityOK {
		t.Errorf("Availability = %q, want ok", openai.Availability)
	}
	if !snapshot.GeneratedAt.IsZero() {
		t.Error("an unparseable generatedAt should leave the zero time")
	}
}

func TestParseCodexBarDashboardRejectsGarbage(t *testing.T) {
	if _, err := quota.ParseCodexBarDashboard([]byte("not json"), nil); err == nil {
		t.Fatal("want a parse error")
	}
}

// fakeRunner stands in for process execution, recording every call so a
// multi-invocation read can be asserted in full.
type fakeRunner struct {
	out  []byte
	err  error
	name string
	args []string

	calls [][]string
	// paceOut, when set, is returned for the usage invocation.
	paceOut []byte
}

func (f *fakeRunner) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	f.name = name
	f.args = args
	f.calls = append(f.calls, args)
	if len(args) > 0 && args[0] == "usage" {
		if f.paceOut == nil {
			return nil, errors.New("no pace configured")
		}
		return f.paceOut, nil
	}
	return f.out, f.err
}

func (f *fakeRunner) callWith(subcommand string) ([]string, bool) {
	for _, args := range f.calls {
		if len(args) > 0 && args[0] == subcommand {
			return args, true
		}
	}
	return nil, false
}

func TestCodexBarReaderAlwaysRequestsRedactedIdentity(t *testing.T) {
	runner := &fakeRunner{out: liveFixture(t)}
	reader := quota.CodexBarReader{Runner: runner}
	if _, err := reader.Read(context.Background()); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if runner.name != quota.DefaultCodexBarCommand {
		t.Errorf("command = %q, want %q", runner.name, quota.DefaultCodexBarCommand)
	}
	got, ok := runner.callWith("dashboard")
	if !ok {
		t.Fatalf("no dashboard invocation; calls = %v", runner.calls)
	}
	want := []string{"dashboard", "--identity", "redacted"}
	if len(got) != len(want) {
		t.Fatalf("args = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("args = %v, want %v", got, want)
		}
	}
}

// The usage surface has no redaction mode, so the guarantee has to come
// from the parser's shape rather than a flag. This pins the invocation so
// a future edit cannot quietly start asking for full identities.
func TestCodexBarReaderNeverRequestsFullIdentity(t *testing.T) {
	runner := &fakeRunner{out: liveFixture(t)}
	reader := quota.CodexBarReader{Runner: runner}
	if _, err := reader.Read(context.Background()); err != nil {
		t.Fatalf("Read: %v", err)
	}
	for _, args := range runner.calls {
		for i, arg := range args {
			if arg != "--identity" {
				continue
			}
			if i+1 >= len(args) || args[i+1] != "redacted" {
				t.Errorf("call %v requests a non-redacted identity", args)
			}
		}
	}
}

func TestCodexBarReaderSkipPaceAvoidsTheSecondInvocation(t *testing.T) {
	runner := &fakeRunner{out: liveFixture(t)}
	reader := quota.CodexBarReader{Runner: runner, SkipPace: true}
	if _, err := reader.Read(context.Background()); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if _, ok := runner.callWith("usage"); ok {
		t.Errorf("SkipPace still ran the usage invocation; calls = %v", runner.calls)
	}
}

// A burn-rate read that fails must not cost us the quota windows we
// already have.
func TestCodexBarReaderKeepsWindowsWhenPaceReadFails(t *testing.T) {
	runner := &fakeRunner{out: liveFixture(t)} // paceOut nil → usage call errors
	reader := quota.CodexBarReader{Runner: runner}
	snapshot, err := reader.Read(context.Background())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	openai, ok := snapshot.Provider("openai")
	if !ok {
		t.Fatal("openai missing")
	}
	if openai.Availability != quota.AvailabilityOK {
		t.Errorf("Availability = %q, want ok", openai.Availability)
	}
	if openai.Pace != nil {
		t.Errorf("Pace = %+v, want nil after a failed burn-rate read", openai.Pace)
	}
}

func TestCodexBarReaderAttachesPaceToTheRightProvider(t *testing.T) {
	runner := &fakeRunner{
		out: liveFixture(t),
		paceOut: []byte(`[{"provider":"codex","pace":{"secondary":{
		  "stage":"farAhead","deltaPercent":39,"expectedUsedPercent":14,
		  "willLastToReset":false,"etaSeconds":73570,
		  "summary":"39% in deficit | Expected 14% used | Runs out in 20h 27m"}}}]`),
	}
	reader := quota.CodexBarReader{Runner: runner}
	snapshot, err := reader.Read(context.Background())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	openai, _ := snapshot.Provider("openai")
	if openai.Pace == nil {
		t.Fatal("pace was not attached to the openai family")
	}
	if !openai.Pace.Overspending() {
		t.Error("want Overspending for a window that will not last to reset")
	}
	if openai.Pace.ExhaustsIn != 73570*time.Second {
		t.Errorf("ExhaustsIn = %v, want 73570s", openai.Pace.ExhaustsIn)
	}
	gemini, _ := snapshot.Provider("gemini")
	if gemini.Pace != nil {
		t.Errorf("pace leaked onto gemini: %+v", gemini.Pace)
	}
}

// The usage payload carries account emails and has no redaction flag.
// The parser's field set is the guarantee, so assert the type genuinely
// cannot carry identity through.
func TestParseCodexBarPaceDropsAccountIdentity(t *testing.T) {
	payload := []byte(`[{"provider":"codex","usage":{"accountEmail":"someone@example.com"},
	  "pace":{"secondary":{"stage":"onTrack","willLastToReset":true,"deltaPercent":1}}}]`)
	byID, err := quota.ParseCodexBarPace(payload)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	pace, ok := byID["codex"]
	if !ok {
		t.Fatal("codex pace missing")
	}
	if pace.Overspending() {
		t.Error("an on-track window must not read as overspending")
	}
	rendered, err := json.Marshal(pace)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(rendered), "example.com") {
		t.Errorf("account identity survived the parse: %s", rendered)
	}
}

func TestParseCodexBarPaceTakesTheMostPressingRung(t *testing.T) {
	payload := []byte(`[{"provider":"codex","pace":{
	  "primary":{"stage":"onTrack","willLastToReset":true,"deltaPercent":2},
	  "secondary":{"stage":"farAhead","willLastToReset":false,"deltaPercent":39}}}]`)
	byID, err := quota.ParseCodexBarPace(payload)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !byID["codex"].Overspending() {
		t.Error("a provider with any window that will not last must read as overspending")
	}
	if byID["codex"].DeltaPercent != 39 {
		t.Errorf("DeltaPercent = %v, want the worst rung's 39", byID["codex"].DeltaPercent)
	}
	if byID["codex"].Window != "weekly" {
		t.Errorf("Window = %q, want the week the worst rung was measured on", byID["codex"].Window)
	}
}

func TestNilPaceIsNotOverspending(t *testing.T) {
	var p *quota.Pace
	if p.Overspending() {
		t.Error("a missing burn-rate reading must never read as overspending")
	}
}

func TestCodexBarReaderReportsCommandFailure(t *testing.T) {
	runner := &fakeRunner{err: errors.New("codexbar: not installed")}
	reader := quota.CodexBarReader{Runner: runner}
	snapshot, err := reader.Read(context.Background())
	if err == nil {
		t.Fatal("want an error when the command fails")
	}
	if snapshot != nil {
		t.Error("want a nil snapshot on failure")
	}
}

// ADR-038 requires every consumer to reject CodexBar versions below
// the audited minimum before acting on a reading.
func TestMeetsMinCodexBarVersion(t *testing.T) {
	tests := []struct {
		name      string
		installed string
		want      bool
	}{
		{name: "audited version", installed: "0.49.0", want: true},
		{name: "well above the floor", installed: "0.49.2", want: true},
		{name: "future major version", installed: "1.0.0", want: true},
		{name: "below the floor", installed: "0.48.9", want: false},
		{name: "well below the floor", installed: "0.30.0", want: false},
		{name: "unparseable version does not meet the floor", installed: "not-a-version", want: false},
		{name: "empty version does not meet the floor", installed: "", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := quota.MeetsMinCodexBarVersion(tt.installed); got != tt.want {
				t.Errorf("MeetsMinCodexBarVersion(%q) = %t, want %t", tt.installed, got, tt.want)
			}
		})
	}
}

// A provider can overspend on two windows at once. The breaker names the worse
// one, and the other has to be there when that one resets.
func TestParseCodexBarPaceKeepsEveryOverspentWindow(t *testing.T) {
	byID, err := quota.ParseCodexBarPace([]byte(`[{"provider":"codex","pace":{
	  "primary":{"deltaPercent":50,"willLastToReset":false,"summary":"session"},
	  "secondary":{"deltaPercent":30,"willLastToReset":false,"summary":"week"},
	  "tertiary":{"deltaPercent":60,"willLastToReset":true,"summary":"fine"}}}]`))
	if err != nil {
		t.Fatal(err)
	}
	pace := byID["codex"]
	if pace == nil || pace.Window != "session" || len(pace.Others) != 1 || pace.Others[0].Window != "weekly" {
		t.Errorf("%+v, want the session's burn rate and the week's behind it", pace)
	}
}

// The burn rate that counts is the one whose window is empty first, however far
// ahead of pace another is. One with no estimate comes after those with one.
func TestParseCodexBarPacePutsTheFirstToRunOutFirst(t *testing.T) {
	rung := func(delta, eta int) string {
		return fmt.Sprintf(`{"deltaPercent":%d,"willLastToReset":false,"etaSeconds":%d,"summary":"%d in %d"}`, delta, eta, delta, eta)
	}
	const unknown = `{"deltaPercent":%d,"willLastToReset":false,"summary":"%d"}`
	for name, tc := range map[string]struct {
		session, weekly, first string
	}{
		"the week, at a smaller overspend":    {rung(50, 900), rung(20, 100), "weekly"},
		"the session, at a smaller overspend": {rung(20, 100), rung(50, 900), "session"},
		"together, at a larger overspend":     {rung(20, 100), rung(50, 100), "weekly"},
		"the only one with an estimate":       {fmt.Sprintf(unknown, 50, 50), rung(20, 900), "weekly"},
		"none with an estimate":               {fmt.Sprintf(unknown, 50, 50), fmt.Sprintf(unknown, 20, 20), "session"},
		"nothing between them":                {rung(20, 100), rung(20, 100), "session"},
	} {
		for range 10 { // The order of a JSON object is lost.
			byID, err := quota.ParseCodexBarPace(fmt.Appendf(nil, `[{"provider":"codex","pace":{"primary":%s,"secondary":%s,"tertiary":{"deltaPercent":90,"willLastToReset":true}}}]`, tc.session, tc.weekly))
			if err != nil {
				t.Fatal(err)
			}
			if p := byID["codex"]; p.Window != tc.first || len(p.Others) != 1 || p.Others[0].Window == tc.first {
				t.Errorf("%s: %+v, want the %s one", name, p, tc.first)
				break
			}
		}
	}
}
