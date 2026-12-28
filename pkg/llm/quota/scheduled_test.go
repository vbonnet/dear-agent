package quota_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/pkg/llm/quota"
)

func TestScheduledReadingRejectsAmbiguousOptOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "latest.json")
	for _, row := range []string{
		`{"family":"openai","disabled":true}`,
		`{"family":"openai","meter":"codex","disabled":true,"windows":[{"remainingPercent":0}]}`,
		`{"family":"openai","meter":"codex","disabled":true,"refusedUntil":"2026-10-01T00:02:00Z"}`,
		`{"family":"openai","meter":"codex","disabled":false}`,
	} {
		data := fmt.Sprintf(`{"version":2,"generatedAt":"2026-10-01T00:00:00Z","providers":[%s]}`, row)
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := quota.ReadStateFile(path); err == nil {
			t.Errorf("accepted ambiguous scheduled state %s", row)
		}
	}
}

func TestScheduledReadings(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	path := filepath.Join(t.TempDir(), "latest.json")
	s := &quota.State{GeneratedAt: now, Providers: []quota.ProviderState{{Family: "openai", Readable: true, UpdatedAt: now.Add(-10 * time.Minute), Windows: []quota.WindowState{
		{RemainingPercent: 72}, {RemainingPercent: 0},
	}}}}
	if err := os.WriteFile(quota.ScheduleMarkerPath(path), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := quota.WriteScheduledState(path, s); err != nil {
		t.Fatal(err)
	}
	got, err := quota.ReadStateFile(path)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := got.Provider("openai")
	if !ok || !p.UpdatedAt.Equal(s.Providers[0].UpdatedAt) || len(p.Windows) != 2 || p.BreakerState != "open" || got.RefreshWarning(now) == "" {
		t.Fatalf("lost window or provider clock: %+v", got)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0600 {
		t.Fatal("state must be private")
	}
	for _, w := range []string{`{}`, `{"remainingPercent":null}`, `{"remainingPercent":-1}`, `{"remainingPercent":101}`} {
		malformed := fmt.Sprintf(`{"version":2,"generatedAt":%q,"providers":[{"family":"openai","windows":[%s]}]}`, now.Format(time.RFC3339), w)
		if err := os.WriteFile(path, []byte(malformed), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := quota.ReadStateFile(path); err == nil {
			t.Errorf("bad window accepted: %s", w)
		}
	}
}

// A newer dashboard can't renew an earlier refusal. When it ends, the live
// window still decides whether the provider has room for work.
func TestScheduledRepublishKeepsTheOriginalRefusalDeadline(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	path := filepath.Join(t.TempDir(), "latest.json")
	publish := func(s *quota.State) *quota.State {
		t.Helper()
		if err := quota.WriteScheduledState(path, s); err != nil {
			t.Fatal(err)
		}
		got, err := quota.ReadStateFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for left, want := range map[float64]quota.BreakerState{18: quota.BreakerClosed, 0: quota.BreakerOpen} {
		// No provider clock. Only the original dashboard dated this refusal.
		first := publish(&quota.State{GeneratedAt: now, Providers: []quota.ProviderState{{
			Family: "openai", Readable: true, BreakerState: string(quota.BreakerOpen),
			Windows: []quota.WindowState{{RemainingPercent: left, ResetAt: &reset}},
		}}})
		p, _ := first.Provider("openai")
		if p.RefusedUntil == nil || !p.RefusedUntil.Before(reset) {
			t.Fatalf("missing refusal distinct from the window reset: %+v", p)
		}
		end := *p.RefusedUntil
		next := publish(&quota.State{GeneratedAt: now.Add(quota.RefreshPeriod), Providers: first.Providers})
		before, _ := next.At(end.Add(-time.Nanosecond), quota.DefaultMaxSnapshotAge).Provider("openai")
		if !before.Readable || before.BreakerState != string(quota.BreakerOpen) {
			t.Errorf("%.0f%% left: refusal ended early: %+v", left, before)
		}
		after, _ := next.At(end, quota.DefaultMaxSnapshotAge).Provider("openai")
		if !after.Readable || after.RemainingPercent != left || after.RefusedUntil != nil || after.BreakerState != string(want) {
			t.Errorf("%.0f%% left at %s: want %s without a carried refusal, got %+v", left, end, want, after)
		}
	}
}

// Two tools can feed one plan. Two rows from the same one leave no way to tell
// which counts.
func TestScheduledReadingRejectsARowListedTwice(t *testing.T) {
	const rows = `{"family":"gemini","meter":"gemini","windows":[{"remainingPercent":90}]},{"family":"gemini","meter":%q,"windows":[{"remainingPercent":0}]}`
	for second, valid := range map[string]bool{"antigravity": true, "gemini": false} {
		data := fmt.Sprintf(`{"version":2,"generatedAt":%q,"providers":[`+rows+`]}`, time.Now().UTC().Format(time.RFC3339), second)
		s, err := quota.ParseState([]byte(data))
		if (err == nil) != valid {
			t.Errorf("%s: %v", second, err)
		}
		if p, _ := s.Provider("gemini"); valid && (p.SourceID != second || p.BreakerState != "open") {
			t.Errorf("read it as %+v", s.Providers)
		}
	}
}

// CodexBar can sample a plan just after it stamps the dashboard.
func TestScheduledReadingAcceptsASampleNewerThanItsDashboard(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	path := filepath.Join(t.TempDir(), "latest.json")
	s := &quota.State{GeneratedAt: now.Add(-2 * time.Second), WrittenAt: now, Providers: []quota.ProviderState{
		{Family: "openai", SourceID: "codex", Readable: true, UpdatedAt: now, Windows: []quota.WindowState{{RemainingPercent: 66}}},
	}}
	if err := quota.WriteScheduledState(path, s); err != nil {
		t.Fatal(err)
	}
}

// A plan whose only window reset while CodexBar was being read has nothing left
// to publish. That must not cost the other plans their reading.
func TestScheduledReadingLeavesOutAPlanThatJustReset(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	path := filepath.Join(t.TempDir(), "latest.json")
	reset := quota.ProviderState{Family: "openai", Readable: true, Windows: []quota.WindowState{{RemainingPercent: 0, ResetAt: &now}}}
	healthy := quota.ProviderState{Family: "gemini", Readable: true, Windows: []quota.WindowState{{RemainingPercent: 66}}}
	s := &quota.State{GeneratedAt: now.Add(-time.Second), WrittenAt: now, Providers: []quota.ProviderState{reset, healthy}}
	if err := quota.WriteScheduledState(path, s); err != nil {
		t.Fatal(err)
	}
	got, err := quota.ReadStateFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := got.Provider("gemini"); !ok || p.RemainingPercent != 66 || len(got.Providers) != 1 {
		t.Errorf("published %+v", got.Providers)
	}
	s.Providers = s.Providers[:1]
	if err := quota.WriteScheduledState(path, s); err == nil {
		t.Error("published a reading with no plan in it")
	}
}

// The warning is about the number a launch is judged by now. A source that has
// run out stops counting once another answers for the plan, and not before.
func TestScheduledWarningGoesByTheBindingSource(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	source := func(id string, age time.Duration, left float64, resets time.Duration) quota.ProviderState {
		reset := now.Add(resets)
		return quota.ProviderState{Family: "gemini", SourceID: id, Readable: true, UpdatedAt: now.Add(-age), Windows: []quota.WindowState{{RemainingPercent: left, ResetAt: &reset}}}
	}
	fresh := source("antigravity", 0, 75, time.Hour)
	for name, tc := range map[string]struct {
		plans []quota.ProviderState
		after time.Duration
		want  string
	}{
		"a fresh source":                        {[]quota.ProviderState{fresh}, 0, ""},
		"an old refusal that still counts":      {[]quota.ProviderState{source("gemini", 11*time.Minute, 0, time.Hour), fresh}, 0, "quota refresh overdue"},
		"an old one with more room":             {[]quota.ProviderState{source("gemini", 11*time.Minute, 90, time.Hour), fresh}, 0, ""},
		"one that has reset since":              {[]quota.ProviderState{source("gemini", 9*time.Minute, 0, time.Minute), fresh}, 2 * time.Minute, ""},
		"one that has aged out since":           {[]quota.ProviderState{source("gemini", 14*time.Minute, 0, time.Hour), fresh}, 2 * time.Minute, ""},
		"one that has reset, with no other":     {[]quota.ProviderState{source("gemini", 9*time.Minute, 0, time.Minute)}, 2 * time.Minute, "quota refresh overdue"},
		"one that has aged out, with no other":  {[]quota.ProviderState{source("gemini", 14*time.Minute, 0, time.Hour)}, 2 * time.Minute, "quota stale"},
		"another plan's fresh source beside it": {[]quota.ProviderState{source("gemini", 14*time.Minute, 0, time.Hour), {Family: "openai", SourceID: "codex", Readable: true, UpdatedAt: now, Windows: fresh.Windows}}, 2 * time.Minute, "quota stale"},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "latest.json")
			if err := os.WriteFile(quota.ScheduleMarkerPath(path), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := quota.WriteScheduledState(path, &quota.State{GeneratedAt: now, WrittenAt: now, Providers: tc.plans}); err != nil {
				t.Fatal(err)
			}
			got, err := quota.ReadStateFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if status := got.RefreshStatus(now.Add(tc.after)); status != tc.want {
				t.Errorf("status %q, want %q", status, tc.want)
			}
		})
	}
}

// The tool that binds a plan comes first, in the file and once it is read, for
// whoever takes the first match.
func TestScheduledReadingListsTheBindingToolFirst(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	path := filepath.Join(t.TempDir(), "latest.json")
	plan := func(tool string, left float64) quota.ProviderState {
		return quota.ProviderState{Family: "gemini", SourceID: tool, Readable: true, UpdatedAt: now, Windows: []quota.WindowState{{RemainingPercent: left}}}
	}
	for _, plans := range [][]quota.ProviderState{{plan("antigravity", 80), plan("gemini", 0)}, {plan("gemini", 0), plan("antigravity", 80)}} {
		if err := quota.WriteScheduledState(path, &quota.State{GeneratedAt: now, WrittenAt: now, Providers: plans}); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Index(data, []byte(`"meter": "gemini"`)) > bytes.Index(data, []byte(`"meter": "antigravity"`)) {
			t.Errorf("the empty one is written second:\n%s", data)
		}
		s, err := quota.ReadStateFile(path)
		if err != nil || len(s.Providers) != 2 || s.Providers[0].SourceID != "gemini" {
			t.Errorf("read as %+v (%v)", s, err)
		}
	}
	const unsorted = `{"version":2,"generatedAt":%q,"providers":[{"family":"gemini","meter":"antigravity","windows":[{"remainingPercent":80}]},{"family":"gemini","meter":"gemini","windows":[{"remainingPercent":0}]}]}`
	if s, err := quota.ParseState(fmt.Appendf(nil, unsorted, now.Format(time.RFC3339))); err != nil || s.Providers[0].SourceID != "gemini" {
		t.Errorf("parsed as %+v (%v)", s, err)
	}
}

// A window that has reset by either clock is over, whichever is the later one.
func TestScheduledReadingLeavesOutAWindowResetByEitherClock(t *testing.T) {
	generated := time.Now().UTC().Truncate(time.Second)
	reset := generated.Add(-time.Second)
	for name, written := range map[string]time.Time{"none": {}, "earlier": generated.Add(-2 * time.Second), "the same": generated, "later": generated.Add(2 * time.Second)} {
		path := filepath.Join(t.TempDir(), "latest.json")
		s := &quota.State{GeneratedAt: generated, WrittenAt: written, Providers: []quota.ProviderState{
			{Family: "openai", Readable: true, Windows: []quota.WindowState{{RemainingPercent: 0, ResetAt: &reset}}},
			{Family: "gemini", Readable: true, Windows: []quota.WindowState{{RemainingPercent: 74}}},
		}}
		if err := quota.WriteScheduledState(path, s); err != nil {
			t.Errorf("write time %s: %v", name, err)
			continue
		}
		got, err := quota.ReadStateFile(path)
		if p, _ := got.Provider("gemini"); err != nil || p.RemainingPercent != 74 || len(got.Providers) != 1 {
			t.Errorf("write time %s: %+v (%v)", name, got, err)
		}
	}
}
