package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/pkg/llm/quota"
)

func TestQuotaPublication(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "latest.json")
	bin := filepath.Join(dir, "codexbar")
	t.Setenv("QUOTA_FIXTURE", filepath.Join(dir, "dashboard"))
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nif [ \"$1\" = dashboard ]; then cat \"$QUOTA_FIXTURE\"; else echo '[]'; fi\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd, _, err := rootCmd.Find([]string{"quota-meter"})
	if err != nil || cmd.Name() != "quota-meter" {
		t.Fatalf("missing publisher: %v", err)
	}
	cmd = newQuotaMeterCommand()
	cmd.SetContext(t.Context())
	run := func(refresh bool, want string) {
		t.Helper()
		if err := cmd.ParseFlags([]string{"--state-file", path, "--command", bin, fmt.Sprintf("--refresh=%t", refresh)}); err != nil {
			t.Fatal(err)
		}
		err := cmd.RunE(cmd, nil)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Fatalf("want error containing %q, got %v", want, err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	write := func(at time.Time, providers string) {
		t.Helper()
		data := fmt.Sprintf(`{"schemaVersion":1,"host":{"codexBarVersion":"0.49.2"},"generatedAt":%q,"providers":[%s]}`, at.Format(time.RFC3339), providers)
		if err := os.WriteFile(os.Getenv("QUOTA_FIXTURE"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const empty = `{"id":"claude","windows":[{"label":"week","remainingPercent":0}]}`
	const full = `{"id":"claude","windows":[{"label":"week","remainingPercent":99}]}`
	run(false, "missing")
	write(now, empty)
	run(true, "")
	for _, tc := range []struct{ family, want string }{{"anthropic", "exhausted"}, {"openai", "missing"}} {
		probe := newQuotaMeterCommand()
		probe.SetContext(t.Context())
		if err := probe.ParseFlags([]string{"--state-file", path, "--json", "--check", "--family", tc.family}); err != nil {
			t.Fatal(err)
		}
		if err := probe.RunE(probe, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.family, err)
		}
	}
	write(now.Add(-time.Minute), full)
	run(true, "older")
	write(now.Add(-time.Hour), full)
	run(true, "stale")
	write(now.Add(time.Second), "")
	run(true, "missing")
	write(now.Add(time.Second), `{"id":"claude","updatedAt":"2000-01-01T00:00:00Z","windows":[{"remainingPercent":50}]}`)
	run(true, "stale")
	s, err := quota.ReadStateFile(path)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := s.Provider("anthropic")
	if !ok || p.BreakerState != "open" || !s.GeneratedAt.Equal(now) {
		t.Fatalf("lost newer exhaustion: %+v", s)
	}
	s.GeneratedAt = now.Add(-time.Hour)
	if err := quota.WriteStateFile(path, s); err != nil {
		t.Fatal(err)
	}
	run(false, "stale")
}

// ADR-038 trusts no CodexBar older than the version that was reviewed. A
// refresh that meets one must fail and leave the last good reading alone.
func TestRefreshRefusesAnUnreviewedCodexBar(t *testing.T) {
	dir := t.TempDir()
	path, bin, dashboard := filepath.Join(dir, "latest.json"), filepath.Join(dir, "codexbar"), filepath.Join(dir, "dashboard")
	t.Setenv("QUOTA_FIXTURE", dashboard)
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nif [ \"$1\" = dashboard ]; then cat \"$QUOTA_FIXTURE\"; else echo '[]'; fi\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	refresh := func(host string, remaining int) error {
		t.Helper()
		data := fmt.Sprintf(`{"schemaVersion":1,"host":%s,"generatedAt":%q,"providers":[{"id":"claude","windows":[{"label":"week","remainingPercent":%d}]}]}`,
			host, time.Now().UTC().Format(time.RFC3339), remaining)
		if err := os.WriteFile(dashboard, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := newQuotaMeterCommand()
		cmd.SetContext(t.Context())
		cmd.SetOut(io.Discard)
		if err := cmd.ParseFlags([]string{"--refresh", "--state-file", path, "--command", bin}); err != nil {
			t.Fatal(err)
		}
		return cmd.RunE(cmd, nil)
	}
	if err := refresh(fmt.Sprintf(`{"codexBarVersion":%q}`, quota.MinAuditedCodexBarVersion), 60); err != nil {
		t.Fatalf("the reviewed version must publish: %v", err)
	}
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, host := range map[string]string{
		"below the floor": `{"codexBarVersion":"0.48.9"}`,
		"not a version":   `{"codexBarVersion":"nightly"}`,
		"no version":      `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := refresh(host, 90); err == nil || !strings.Contains(err.Error(), quota.MinAuditedCodexBarVersion) {
				t.Errorf("want an error naming the floor, got %v", err)
			}
			if after, err := os.ReadFile(path); err != nil || string(after) != string(good) {
				t.Errorf("the last good reading changed (%v): %s", err, after)
			}
		})
	}
}

func TestConcurrentQuotaPublication(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota", "latest.json")
	now := time.Now().UTC().Add(-time.Minute)
	start := make(chan struct{})
	done := make(chan error, 12)
	for i := range cap(done) {
		go func() {
			<-start
			done <- publishQuotaReading(path, &quota.State{
				Version: quota.StateFileVersion, GeneratedAt: now.Add(-time.Duration(i) * time.Second),
				Providers: []quota.ProviderState{{Family: "openai", Readable: true, RoutingClass: "healthy", BreakerState: "closed"}},
			})
		}()
	}
	close(start)
	for range cap(done) {
		if err := <-done; err != nil && !strings.Contains(err.Error(), "older") {
			t.Error(err)
		}
	}
	got, err := quota.ReadStateFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.GeneratedAt.Equal(now) {
		t.Fatalf("latest %v, want %v", got.GeneratedAt, now)
	}
}

func TestQuotaProviderCannotRegressInsideNewDashboard(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota.json")
	now := time.Now().UTC().Add(-time.Minute)
	write := func(dashboard, provider time.Time, breaker string) error {
		return publishQuotaReading(path, &quota.State{
			Version: quota.StateFileVersion, GeneratedAt: dashboard,
			Providers: []quota.ProviderState{{
				Family: "anthropic", Readable: true, RoutingClass: "avoid",
				UpdatedAt: provider, BreakerState: breaker,
			}},
		})
	}
	breaker := func() string {
		t.Helper()
		s, err := quota.ReadStateFile(path)
		if err != nil {
			t.Fatal(err)
		}
		p, _ := s.Provider("anthropic")
		return p.BreakerState
	}
	if err := write(now, now, "open"); err != nil {
		t.Fatal(err)
	}
	for _, older := range []time.Time{now.Add(-time.Minute), {}, now} {
		if err := write(now.Add(time.Second), older, "closed"); err != nil {
			t.Fatal(err)
		}
		if got := breaker(); got != "open" {
			t.Fatalf("an older or unconfirmed recovery (%v) left the breaker %s", older, got)
		}
	}
	// Same dashboard second as the entry on disk, but a newer sample of the plan.
	if err := write(now.Add(time.Second), now.Add(time.Second), "closed"); err != nil {
		t.Fatal(err)
	}
	if got := breaker(); got != "closed" {
		t.Fatalf("a newer sample left the breaker %s", got)
	}
}

// The capture in testdata is what CodexBar printed on a real machine: Claude
// is enabled but signed out, Codex and Antigravity have readings. One plan
// nobody can read must not cost the other two theirs.
func TestQuotaPublicationSurvivesOneSignedOutPlan(t *testing.T) {
	dir := t.TempDir()
	raw, err := os.ReadFile("../../../pkg/llm/quota/testdata/codexbar-dashboard-live.json")
	if err != nil {
		t.Fatal(err)
	}
	// Move the capture to the present, seconds and all, so only its age changes.
	now := time.Now().UTC().Truncate(time.Second)
	captured := time.Date(2026, 8, 11, 20, 43, 2, 0, time.UTC)
	live := regexp.MustCompile(`"(generatedAt|updatedAt|resetAt)"\s*:\s*"([^"]+)"`).ReplaceAllStringFunc(string(raw), func(field string) string {
		key, value, _ := strings.Cut(field, ":")
		at, parseErr := time.Parse(time.RFC3339, strings.Trim(value, ` "`))
		if parseErr != nil {
			t.Fatal(parseErr)
		}
		return fmt.Sprintf(`%s:%q`, key, now.Add(at.Sub(captured)).Format(time.RFC3339))
	})
	fixture := filepath.Join(dir, "dashboard")
	if err := os.WriteFile(fixture, []byte(live), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUOTA_FIXTURE", fixture)
	bin := filepath.Join(dir, "codexbar")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nif [ \"$1\" = dashboard ]; then cat \"$QUOTA_FIXTURE\"; else echo '[]'; fi\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "latest.json")
	cmd := newQuotaMeterCommand()
	cmd.SetContext(t.Context())
	var out strings.Builder
	cmd.SetOut(&out)
	if err := cmd.ParseFlags([]string{"--refresh", "--state-file", path, "--command", bin}); err != nil {
		t.Fatal(err)
	}
	if err := cmd.RunE(cmd, nil); err != nil {
		t.Fatalf("one signed-out plan stopped every reading: %v", err)
	}
	s, err := quota.ReadStateFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for family, readable := range map[string]bool{"openai": true, "gemini": true, "anthropic": false} {
		if p, ok := s.Provider(family); !ok || p.Readable != readable {
			t.Errorf("%s: published %t, readable %t, want readable %t", family, ok, p.Readable, readable)
		}
	}
	if !strings.Contains(out.String(), "anthropic (claude): no reading") {
		t.Errorf("the plan without a reading is not named:\n%s", out.String())
	}
}

// A failed read turns a plan unknown, and unknown admits work. So it may
// replace a reading that had room, but never a fresh exhaustion. Either way the
// other plans' new readings go out: here Codex has just run out as well.
func TestFailedReadCannotLiftExhaustionOrHoldBackOtherPlans(t *testing.T) {
	now := time.Now().UTC().Add(-time.Minute)
	reset := now.Add(24 * time.Hour)
	plan := func(family, breaker string) quota.ProviderState {
		return quota.ProviderState{Family: family, Readable: true, RoutingClass: "healthy", BreakerState: breaker, ResetsAt: &reset}
	}
	signedOut := quota.ProviderState{Family: "anthropic", RoutingClass: "unknown", BreakerState: "closed", Availability: "auth_required"}
	for _, tc := range []struct {
		name, before, want string
		sampled            time.Duration
		next               []quota.ProviderState
	}{
		{"room left", "closed", "closed", 0, []quota.ProviderState{signedOut}},
		{"exhausted, then signed out", "open", "open", 0, []quota.ProviderState{signedOut}},
		{"exhausted, then missing", "open", "open", 0, nil},
		{"exhausted too long ago", "open", "closed", -20 * time.Minute, []quota.ProviderState{signedOut}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "quota.json")
			claude := plan("anthropic", tc.before)
			claude.UpdatedAt = now.Add(tc.sampled)
			before, after := plan("openai", "closed"), plan("openai", "open")
			before.UpdatedAt, after.UpdatedAt = now, now.Add(time.Second)
			first := &quota.State{Version: quota.StateFileVersion, GeneratedAt: now, Providers: []quota.ProviderState{claude, before}}
			if err := publishQuotaReading(path, first); err != nil {
				t.Fatal(err)
			}
			second := &quota.State{Version: quota.StateFileVersion, GeneratedAt: now.Add(time.Second), Providers: append([]quota.ProviderState{after}, tc.next...)}
			if err := publishQuotaReading(path, second); err != nil {
				t.Fatal(err)
			}
			s, err := quota.ReadStateFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if p, _ := s.Provider("openai"); p.BreakerState != "open" {
				t.Errorf("openai ran out and is published as %s", p.BreakerState)
			}
			p, ok := s.Provider("anthropic")
			if !ok || p.BreakerState != tc.want {
				t.Errorf("anthropic is published %t as %q, want %q", ok, p.BreakerState, tc.want)
			}
			if tc.want == "open" && !p.UpdatedAt.Equal(claude.UpdatedAt) {
				t.Errorf("a carried reading was redated from %s to %s", claude.UpdatedAt, p.UpdatedAt)
			}
		})
	}
}

// A file from before plans carried their own time: the dashboard's time is the
// exhausted sample's, so an older recovery in a newer dashboard can't lift it.
func TestUndatedExhaustionIsAsOldAsItsDashboard(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota.json")
	now := time.Now().UTC()
	plan := func(at time.Time, breaker string) *quota.State {
		return &quota.State{Version: quota.StateFileVersion, GeneratedAt: now.Add(-time.Minute), Providers: []quota.ProviderState{
			{Family: "anthropic", UpdatedAt: at, Readable: true, RoutingClass: "avoid", BreakerState: breaker},
		}}
	}
	if err := quota.WriteStateFile(path, plan(time.Time{}, "open")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		sampled time.Duration
		want    string
	}{{-2 * time.Minute, "open"}, {-30 * time.Second, "closed"}} {
		next := plan(now.Add(tc.sampled), "closed")
		next.GeneratedAt = now
		if err := publishQuotaReading(path, next); err != nil {
			t.Fatal(err)
		}
		s, err := quota.ReadStateFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if p, _ := s.Provider("anthropic"); p.BreakerState != tc.want {
			t.Errorf("a recovery sampled %s ago left the breaker %s, want %s", -tc.sampled, p.BreakerState, tc.want)
		}
	}
}

// One plan dated in the future, beside a good one, must not block launches and
// must not outrank the correctly dated samples that follow.
func TestFutureDatedPlanIsNotPublishedAsAReading(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota.json")
	now := time.Now().UTC()
	publish := func(generated, claude time.Time, breaker string) quota.ProviderState {
		t.Helper()
		if err := publishQuotaReading(path, &quota.State{Version: quota.StateFileVersion, GeneratedAt: generated, Providers: []quota.ProviderState{
			{Family: "anthropic", UpdatedAt: claude, Readable: true, RoutingClass: "avoid", BreakerState: breaker},
			{Family: "openai", UpdatedAt: generated, Readable: true, RoutingClass: "healthy", BreakerState: "closed"},
		}}); err != nil {
			t.Fatal(err)
		}
		s, err := quota.ReadStateFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if p, _ := s.Provider("openai"); !p.Readable {
			t.Errorf("lost the good plan: %+v", p)
		}
		p, _ := s.Provider("anthropic")
		return p
	}
	if p := publish(now.Add(-time.Minute), now.Add(time.Hour), "open"); p.Readable || p.BreakerState != "closed" {
		t.Errorf("published a plan dated in the future: %+v", p)
	}
	if p := publish(now, now, "closed"); !p.Readable {
		t.Errorf("the next good sample didn't get through: %+v", p)
	}
}

// The file is fresh, but Claude's own sample in it has run out.
func TestQuotaCheckSkipsAPlanWhoseSampleHasRunOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota.json")
	now := time.Now().UTC()
	err := quota.WriteStateFile(path, &quota.State{Version: quota.StateFileVersion, GeneratedAt: now.Add(-2 * time.Minute), Providers: []quota.ProviderState{
		{Family: "anthropic", UpdatedAt: now.Add(-16 * time.Minute), Readable: true, RoutingClass: "avoid", BreakerState: "open"},
		{Family: "openai", UpdatedAt: now.Add(-2 * time.Minute), Readable: true, RoutingClass: "healthy", BreakerState: "closed", RemainingPercent: 70},
	}})
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) error {
		cmd := newQuotaMeterCommand()
		cmd.SetContext(t.Context())
		cmd.SetOut(io.Discard)
		if err := cmd.ParseFlags(append(args, "--state-file", path)); err != nil {
			t.Fatal(err)
		}
		return cmd.RunE(cmd, nil)
	}
	if err := run("--check", "--family", "anthropic"); err == nil || !strings.Contains(err.Error(), "old, past the") {
		t.Errorf("a 16-minute-old sample still answered: %v", err)
	}
	if err := run("--check"); err != nil {
		t.Errorf("openai has room: %v", err)
	}
}

func TestPublicationHonorsSourceOptOut(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	const cached = `{"label":"Gemini","remainingPercent":0},{"label":"Claude/GPT","remainingPercent":0}`
	const other = `,{"id":"claude","windows":[{"label":"week","remainingPercent":90}]}`
	const disabled = `{"id":"antigravity","enabled":false}`
	for name, tc := range map[string]struct {
		providers string
		diagnosis bool
	}{
		"cached budgets": {`{"id":"antigravity","enabled":false,"windows":[` + cached + `]}` + other, true},
		"no windows":     {disabled + other, false},
		"only source":    {disabled, false},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "quota.json")
			publish := func(at time.Time, providers string) *quota.State {
				t.Helper()
				data := fmt.Sprintf(`{"schemaVersion":1,"generatedAt":%q,"providers":[%s]}`, at.Format(time.RFC3339), providers)
				snapshot, err := quota.ParseCodexBarDashboard([]byte(data), nil)
				if err != nil {
					t.Fatal(err)
				}
				meter := quota.New(quota.Options{Reader: snapshotReader{snapshot}, RefreshInterval: -1})
				if _, err := meter.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := publishQuotaReading(path, quota.BuildState(snapshot, meter, quota.NewBreaker(meter, quota.BreakerPolicy{}), at)); err != nil {
					t.Fatal(err)
				}
				s, err := quota.ReadStateFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
			before := publish(now.Add(-time.Minute), `{"id":"antigravity","enabled":true,"windows":[`+cached+`]},
				{"id":"codex","windows":[{"label":"week","remainingPercent":0}]}`)
			after := publish(now, tc.providers)
			if p, ok := after.Provider("openai"); !ok || p.BreakerState != "open" {
				t.Errorf("missing source lost its earlier exhaustion: %+v", p)
			}
			for _, family := range []string{"gemini", quota.PartnerFamily} {
				if p, ok := before.Provider(family); !ok || p.BreakerState != "open" {
					t.Fatalf("expected initial exhaustion for %s, got %+v", family, p)
				}
				p, ok := after.Provider(family)
				if ok && (p.Readable || p.BreakerState == "open" || p.Availability != string(quota.AvailabilityDisabled)) {
					t.Errorf("disabled %s still in effect: %+v", family, p)
				}
				if tc.diagnosis && (!ok || len(p.Windows) != 1) {
					t.Errorf("lost cached %s diagnostic: %+v", family, p)
				}
			}
		})
	}
}

func TestPublicationReplacesAnUnreadableFile(t *testing.T) {
	now := time.Now().UTC().Add(-time.Minute)
	// Written while the clock was a day ahead. Every reader refuses it, so it must
	// not hold back a reading of today.
	tomorrow, err := json.Marshal(quota.State{
		Version: quota.StateFileVersion, GeneratedAt: now.Add(24 * time.Hour),
		Providers: []quota.ProviderState{{Family: "anthropic", UpdatedAt: now, Readable: true, RoutingClass: "exhausted", BreakerState: "open"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"empty": "", "newer format": `{"version":99}`, "dated tomorrow": string(tomorrow)} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "quota.json")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			err := publishQuotaReading(path, &quota.State{
				Version: quota.StateFileVersion, GeneratedAt: now,
				Providers: []quota.ProviderState{{Family: "openai", Readable: true, RoutingClass: "healthy", BreakerState: "closed"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if got, err := quota.ReadStateFile(path); err != nil || !got.GeneratedAt.Equal(now) || len(got.Providers) != 1 || got.Providers[0].Family != "openai" {
				t.Fatalf("published %+v, %v, want the reading of %v", got, err, now)
			}
		})
	}
}

// A new reading that is already over by the time it is written says nothing
// about any plan. It must not take the place of one that does.
func TestPublicationKeepsAGoodReadingOverAnExpiredOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "latest.json")
	now := time.Now().UTC()
	reading := func(dashboard, sampled time.Time, remaining float64, reset time.Time) *quota.State {
		return &quota.State{Version: quota.StateFileVersion, GeneratedAt: dashboard, Providers: []quota.ProviderState{{
			Family: "openai", UpdatedAt: sampled, Readable: true, RoutingClass: "healthy", BreakerState: "closed", RemainingPercent: remaining, ResetsAt: &reset,
			Windows: []quota.WindowState{{ID: "weekly", RemainingPercent: remaining, UsedPercent: 100 - remaining, ResetAt: &reset}},
		}}}
	}
	later := now.Add(time.Hour)
	if err := publishQuotaReading(path, reading(now.Add(-5*time.Minute), now.Add(-5*time.Minute), 80, later)); err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	minuteAgo := now.Add(-time.Minute)
	for name, next := range map[string]*quota.State{
		"its only window just reset": reading(minuteAgo, minuteAgo, 65, now.Add(-time.Second)),
		"its sample is too old":      reading(minuteAgo, now.Add(-20*time.Minute), 65, later),
		"its sample is not yet":      reading(minuteAgo, now.Add(time.Minute), 65, later),
	} {
		t.Run(name, func(t *testing.T) {
			if err := publishQuotaReading(path, next); err == nil {
				t.Error("published a reading with nothing in it")
			}
			if after, err := os.ReadFile(path); err != nil || string(after) != string(good) {
				t.Errorf("the good reading is gone (%v): %s", err, after)
			}
		})
	}
	if err := publishQuotaReading(path, reading(minuteAgo, minuteAgo, 65, later)); err != nil {
		t.Errorf("a usable reading was refused: %v", err)
	}
}

// When two sources feed one plan, each has a budget of its own. What one says
// never replaces, lifts or hides what the other said.
func TestEachSourceSpeaksOnlyForItself(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	const day = 24 * time.Hour
	// A source sampled that long ago, with what it has left until that reset.
	type sample struct {
		id     string
		age    time.Duration
		left   float64
		resets time.Duration
		weekly float64
	}
	dashboard := func(at time.Time, samples []sample) *quota.State {
		t.Helper()
		snapshot := &quota.Snapshot{GeneratedAt: at}
		for _, s := range samples {
			snapshot.Providers = append(snapshot.Providers, quota.ProviderQuota{
				Family: "gemini", SourceID: s.id, Availability: quota.AvailabilityOK, UpdatedAt: now.Add(-s.age),
				Windows: []quota.Window{
					{ID: "session", RemainingPercent: s.left, ResetAt: now.Add(s.resets)},
					{ID: "weekly", RemainingPercent: s.weekly, ResetAt: now.Add(7 * day)},
				},
			})
		}
		// Built when it was read, before any of its windows reset.
		meter := quota.New(quota.Options{Reader: snapshotReader{snapshot}, RefreshInterval: -1, Now: func() time.Time { return at }})
		if _, err := meter.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		return quota.BuildState(snapshot, meter, quota.NewBreaker(meter, quota.BreakerPolicy{}), at)
	}
	const minute = time.Minute
	gemini := func(age time.Duration, left float64) sample {
		return sample{id: "gemini", age: age, left: left, resets: day, weekly: 80}
	}
	antigravity := func(age time.Duration, left float64) sample {
		return sample{id: "antigravity", age: age, left: left, resets: day, weekly: 80}
	}
	hasReset := func(s sample) sample { s.resets = -minute; return s }
	soon := func(s sample) sample { s.resets = minute; return s }
	for name, tc := range map[string]struct {
		first, second []sample
		open          bool
	}{
		"an older sample beside a fresh source":       {[]sample{gemini(2*minute, 0)}, []sample{gemini(4*minute, 80), antigravity(0, 90)}, true},
		"no sample beside a fresh source":             {[]sample{gemini(2*minute, 0)}, []sample{antigravity(0, 90)}, true},
		"a newer sample":                              {[]sample{gemini(2*minute, 0)}, []sample{gemini(minute, 80), antigravity(5*minute, 90)}, false},
		"a sample from the future":                    {[]sample{gemini(2*minute, 0)}, []sample{gemini(-time.Hour, 80), antigravity(0, 90)}, true},
		"the looser source ran out later":             {[]sample{antigravity(3*minute, 0), gemini(2*minute, 50)}, []sample{antigravity(minute, 70), gemini(2*minute, 50)}, false},
		"both ran out, one recovers":                  {[]sample{gemini(2*minute, 0), antigravity(2*minute, 0)}, []sample{gemini(0, 80), antigravity(2*minute, 0)}, true},
		"both ran out, one answers, with room":        {[]sample{gemini(2*minute, 0), antigravity(2*minute, 0)}, []sample{gemini(0, 80)}, true},
		"both ran out, both recover":                  {[]sample{gemini(2*minute, 0), antigravity(2*minute, 0)}, []sample{gemini(0, 80), antigravity(0, 80)}, false},
		"one reset, and it is the one that answers":   {[]sample{hasReset(gemini(2*minute, 0)), antigravity(2*minute, 0)}, []sample{gemini(0, 80)}, true},
		"one reset, and the other answers, with room": {[]sample{hasReset(gemini(2*minute, 0)), antigravity(2*minute, 0)}, []sample{antigravity(0, 80)}, false},
		"the other runs out behind a carried one":     {[]sample{soon(gemini(2*minute, 0)), antigravity(2*minute, 80)}, []sample{soon(gemini(4*minute, 80)), antigravity(0, 0)}, true},
		"the other runs out, and this one goes quiet": {[]sample{soon(gemini(2*minute, 0)), antigravity(2*minute, 80)}, []sample{antigravity(0, 0)}, true},
		"a carried one resets with nothing behind it": {[]sample{soon(gemini(2*minute, 0)), antigravity(2*minute, 80)}, []sample{antigravity(0, 70)}, false},
	} {
		for _, reversed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, reversed %t", name, reversed), func(t *testing.T) {
				first, second := slices.Clone(tc.first), slices.Clone(tc.second)
				if reversed {
					slices.Reverse(first)
					slices.Reverse(second)
				}
				path := filepath.Join(t.TempDir(), "latest.json")
				if err := quota.WriteStateFile(path, dashboard(now.Add(-2*minute), first)); err != nil {
					t.Fatal(err)
				}
				if err := publishQuotaReading(path, dashboard(now, second)); err != nil {
					t.Fatal(err)
				}
				s, err := quota.ReadStateFile(path)
				if err != nil {
					t.Fatal(err)
				}
				binding, _ := s.Provider("gemini")
				if listed := s.Providers[0]; listed.SourceID != binding.SourceID {
					t.Errorf("listed %s first, but %s binds", listed.SourceID, binding.SourceID)
				}
				// Late enough for the windows that reset soon.
				p, _ := s.At(now.Add(2*minute), quota.DefaultMaxSnapshotAge).Provider("gemini")
				if !p.Readable || (p.BreakerState == string(quota.BreakerOpen)) != tc.open {
					t.Errorf("breaker %s with %.0f%% left at %s (%s)", p.BreakerState, p.RemainingPercent, p.SourceID, p.Reason)
				}
			})
		}
	}
}

type snapshotReader struct{ snapshot *quota.Snapshot }

func (r snapshotReader) Read(context.Context) (*quota.Snapshot, error) { return r.snapshot, nil }
