package quota_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/pkg/llm/quota"
)

func TestScheduledReadings(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	path := filepath.Join(t.TempDir(), "latest.json")
	s := &quota.State{GeneratedAt: now, Providers: []quota.ProviderState{{Family: "openai", Readable: true, UpdatedAt: now.Add(-10 * time.Minute), Windows: []quota.WindowState{
		{RemainingPercent: 72}, {RemainingPercent: 0, UpdatedAt: now.Add(-14 * time.Minute)},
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
	if later, _ := got.At(now.Add(2*time.Minute), quota.DefaultMaxSnapshotAge).Provider("openai"); later.BreakerState != "closed" || later.RemainingPercent != 72 {
		t.Fatalf("the empty window outlived its own sample: %+v", later)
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

// Two rows for one plan leave no way to tell which counts.
func TestScheduledReadingRejectsAPlanListedTwice(t *testing.T) {
	const row = `{"family":"openai","windows":[{"remainingPercent":%d}]}`
	data := fmt.Sprintf(`{"version":2,"generatedAt":%q,"providers":[`+row+`,`+row+`]}`, time.Now().UTC().Format(time.RFC3339), 0, 90)
	if s, err := quota.ParseState([]byte(data)); err == nil {
		t.Errorf("read it as %+v", s.Providers)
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

// Two sources can feed one plan. The warning is about the number a launch is
// judged by, so a newer sample from the other source doesn't silence it.
func TestScheduledWarningGoesByTheBindingWindow(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	path := filepath.Join(t.TempDir(), "latest.json")
	s := &quota.State{GeneratedAt: now, WrittenAt: now, Providers: []quota.ProviderState{{Family: "gemini", Readable: true, UpdatedAt: now, Windows: []quota.WindowState{
		{RemainingPercent: 0, UpdatedAt: now.Add(-11 * time.Minute)}, {RemainingPercent: 80},
	}}}}
	if err := os.WriteFile(quota.ScheduleMarkerPath(path), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := quota.WriteScheduledState(path, s); err != nil {
		t.Fatal(err)
	}
	got, err := quota.ReadStateFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if status := got.RefreshStatus(now); status != "quota refresh overdue" {
		t.Errorf("status %q for an 11-minute-old refusal", status)
	}
}
