package quota_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/pkg/llm/quota"
)

// publish writes a state file built from the given providers and returns
// its path.
func publish(t *testing.T, generatedAt time.Time, providers ...quota.ProviderQuota) string {
	t.Helper()
	snapshot := &quota.Snapshot{Source: "test", GeneratedAt: generatedAt, Providers: providers}
	meter := quota.New(quota.Options{
		Reader:          &stubReader{snapshot: snapshot},
		RefreshInterval: -1,
		Now:             func() time.Time { return generatedAt },
	})
	if _, err := meter.Refresh(context.Background()); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	breaker := quota.NewBreaker(meter, quota.BreakerPolicy{})
	state := quota.BuildState(snapshot, meter, breaker, generatedAt)

	path := filepath.Join(t.TempDir(), "latest.json")
	if err := quota.WriteStateFile(path, state); err != nil {
		t.Fatalf("write state: %v", err)
	}
	return path
}

func TestStateFileRoundTrip(t *testing.T) {
	now := time.Now()
	path := publish(t, now, provider("openai", 48, onTrack()), provider("gemini", 99, nil))

	state, err := quota.ReadStateFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if state.Version != quota.StateFileVersion {
		t.Errorf("Version = %d, want %d", state.Version, quota.StateFileVersion)
	}
	openai, ok := state.Provider("openai")
	if !ok {
		t.Fatal("openai missing from published state")
	}
	if !openai.Readable {
		t.Error("want openai readable")
	}
	if openai.RemainingPercent != 48 {
		t.Errorf("RemainingPercent = %v, want 48", openai.RemainingPercent)
	}
	if openai.BreakerState != string(quota.BreakerClosed) {
		t.Errorf("BreakerState = %q, want closed", openai.BreakerState)
	}
	if len(openai.Windows) == 0 {
		t.Error("want sub-budgets published so consumers need no second read")
	}
}

func TestStateFilePublishesTheBreakerVerdict(t *testing.T) {
	now := time.Now()
	path := publish(t, now, provider("openai", 1, nil))
	state, err := quota.ReadStateFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	openai, _ := state.Provider("openai")
	if openai.BreakerState != string(quota.BreakerOpen) {
		t.Errorf("BreakerState = %q, want open", openai.BreakerState)
	}
	if openai.Reason == "" {
		t.Error("want a reason published alongside the verdict")
	}
}

func TestStateFileMarksAnUnreadableProviderAsSuch(t *testing.T) {
	now := time.Now()
	path := publish(t, now, quota.ProviderQuota{
		Family:       "anthropic",
		SourceID:     "claude",
		Availability: quota.AvailabilityAuthRequired,
		Note:         "No Claude session key found in browser cookies.",
	})
	state, err := quota.ReadStateFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	anthropic, _ := state.Provider("anthropic")
	if anthropic.Readable {
		t.Error("an auth failure must not be published as readable")
	}
	if anthropic.Availability != string(quota.AvailabilityAuthRequired) {
		t.Errorf("Availability = %q, want auth_required", anthropic.Availability)
	}
	if anthropic.BreakerState != string(quota.BreakerClosed) {
		t.Errorf("BreakerState = %q, want closed — unreadable is not exhausted", anthropic.BreakerState)
	}
}

func TestReadStateFileDistinguishesAbsentFromCorrupt(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nothing.json")
	if _, err := quota.ReadStateFile(missing); !errors.Is(err, quota.ErrNoStateFile) {
		t.Errorf("err = %v, want ErrNoStateFile", err)
	}

	corrupt := filepath.Join(t.TempDir(), "corrupt.json")
	if err := os.WriteFile(corrupt, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := quota.ReadStateFile(corrupt)
	if err == nil || errors.Is(err, quota.ErrNoStateFile) {
		t.Errorf("err = %v, want a distinct parse error", err)
	}
}

func TestReadStateFileRejectsAnUnknownVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "future.json")
	body, _ := json.Marshal(map[string]any{"version": quota.StateFileVersion + 1})
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := quota.ReadStateFile(path); err == nil {
		t.Fatal("want an error for an unrecognised state file version")
	}
}

func TestWriteStateFileIsAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "latest.json")
	state := &quota.State{Version: quota.StateFileVersion, GeneratedAt: time.Now()}
	if err := quota.WriteStateFile(path, state); err != nil {
		t.Fatalf("write: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".quota-state-") {
			t.Errorf("temp file %q was left behind", e.Name())
		}
	}
}

func TestSpawnGateRefusesAnExhaustedProvider(t *testing.T) {
	now := time.Now()
	gate := &quota.SpawnGate{
		Path: publish(t, now, provider("openai", 1, nil)),
		Now:  func() time.Time { return now },
	}
	got := gate.AllowSpawn("gpt-5.5-pro")
	if got.Allowed {
		t.Fatal("want the spawn refused on an exhausted provider")
	}
	if got.Family != "openai" {
		t.Errorf("Family = %q, want openai", got.Family)
	}
	err := got.RefusalError()
	if err == nil {
		t.Fatal("want a refusal error")
	}
	if !strings.Contains(err.Error(), "another provider") {
		t.Errorf("refusal should tell the operator what to do instead: %v", err)
	}
}

func TestSpawnGateAllowsAHealthyProvider(t *testing.T) {
	now := time.Now()
	gate := &quota.SpawnGate{
		Path: publish(t, now, provider("gemini", 95, onTrack())),
		Now:  func() time.Time { return now },
	}
	got := gate.AllowSpawn("gemini-3.1-pro")
	if !got.Allowed {
		t.Errorf("want the spawn allowed; reason = %q", got.Reason)
	}
	if got.RefusalError() != nil {
		t.Error("an allowed spawn must produce no refusal error")
	}
}

// The gate's safety property: it is fail-open on every path that is not
// a fresh, positive reading of exhaustion.
func TestSpawnGateFailsOpen(t *testing.T) {
	now := time.Now()
	stale := publish(t, now.Add(-6*time.Hour), provider("openai", 0, overspending()))
	unreadable := publish(t, now, quota.ProviderQuota{
		Family:       "openai",
		Availability: quota.AvailabilityAuthRequired,
		Note:         "sign in",
	})

	tests := []struct {
		name string
		gate *quota.SpawnGate
		want string
	}{
		{name: "nil gate", gate: nil, want: "no quota guardrail is wired"},
		{
			name: "no published reading",
			gate: &quota.SpawnGate{Path: filepath.Join(t.TempDir(), "absent.json"), Now: func() time.Time { return now }},
			want: "no usable quota reading",
		},
		{
			name: "reading past the gating age",
			gate: &quota.SpawnGate{Path: stale, MaxAge: time.Minute, Now: func() time.Time { return now }},
			want: "gating limit",
		},
		{
			name: "provider needs credentials",
			gate: &quota.SpawnGate{Path: unreadable, Now: func() time.Time { return now }},
			want: "unreadable, not exhausted",
		},
		{
			name: "unmapped model",
			gate: &quota.SpawnGate{Path: publish(t, now, provider("openai", 0, nil)), Now: func() time.Time { return now }},
			want: "not mapped",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			model := "gpt-5.5-pro"
			if tc.name == "unmapped model" {
				model = "some-house-model-9000"
			}
			got := tc.gate.AllowSpawn(model)
			if !got.Allowed {
				t.Fatalf("want the spawn allowed; reason = %q", got.Reason)
			}
			if !strings.Contains(got.Reason, tc.want) {
				t.Errorf("Reason = %q, want it to mention %q", got.Reason, tc.want)
			}
			// Fail-open is allowed, but it is not evidence. A caller must be
			// able to tell this pass from a measured one.
			if got.Evaluated {
				t.Error("a fail-open must not report Evaluated")
			}
		})
	}
}

func TestSpawnGateCorruptStateFileFailsOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "corrupt.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := (&quota.SpawnGate{Path: path}).AllowSpawn("gpt-5.5-pro")
	if !got.Allowed {
		t.Errorf("a corrupt reading must not stop work; reason = %q", got.Reason)
	}
}

func TestModelFamilyHeuristic(t *testing.T) {
	tests := map[string]string{
		"claude-opus-4-8":      "anthropic",
		"gpt-5.5-pro":          "openai",
		"codex-mini":           "openai",
		"gemini-3.1-pro":       "gemini",
		"some-house-model-900": "",
	}
	for model, want := range tests {
		if got := quota.ModelFamilyHeuristic(model); got != want {
			t.Errorf("ModelFamilyHeuristic(%q) = %q, want %q", model, got, want)
		}
	}
}

// The built-in heuristic reads vendor tokens out of full model identifiers,
// and every AGM harness default is a bare tier alias that contains none. This
// test pins that blindness in place as a documented property rather than a
// latent surprise: it is why SpawnGate.FamilyForModel exists and why a caller
// that spawns by alias must wire it. Leaving it nil is what made the guardrail
// fail open on the default spawn of every provider.
func TestModelFamilyHeuristicCannotResolveTierAliases(t *testing.T) {
	for _, alias := range []string{"sonnet", "sonnet-200k", "opus", "haiku", "5.5", "3.5-flash", "glm-5.2"} {
		if got := quota.ModelFamilyHeuristic(alias); got != "" {
			t.Errorf("ModelFamilyHeuristic(%q) = %q; if the heuristic learns aliases,"+
				" update SpawnGate's documented contract with it", alias, got)
		}
	}
}

// An unwired gate must announce that it is not checking anything, so an inert
// guardrail cannot pass for a working one.
func TestSpawnGateWarnsOnEveryFailOpen(t *testing.T) {
	var warnings []string
	gate := &quota.SpawnGate{
		Path: filepath.Join(t.TempDir(), "absent.json"),
		Warn: func(msg string) { warnings = append(warnings, msg) },
	}
	got := gate.AllowSpawn("claude-opus-4-8")
	if !got.Allowed || got.Evaluated {
		t.Fatalf("want an unevaluated pass, got Allowed=%v Evaluated=%v", got.Allowed, got.Evaluated)
	}
	if len(warnings) != 1 {
		t.Fatalf("want one warning, got %d: %v", len(warnings), warnings)
	}
	if !strings.Contains(warnings[0], "without checking") {
		t.Errorf("warning does not say the spawn went unchecked: %s", warnings[0])
	}
}

// TestSpawnGateDedupesWarningsByCauseNotByMessage guards against a memory
// leak: the default (nil Warn) path dedupes fail-open warnings so a
// long-running process gets one line per cause instead of wallpaper. The
// dedup key used to be the full formatted message, which embeds dynamic
// detail (a reading's age, an error's text) that changes on every call —
// so a gate stuck failing open for the same static reason would still
// grow the dedup set forever. Two calls whose only difference is dynamic
// detail must now print once, not twice (gemini review on #1325).
func TestSpawnGateDedupesWarningsByCauseNotByMessage(t *testing.T) {
	// Warning deduplication lasts for the process lifetime. Exercise the
	// real default warning channel in a fresh process on every repetition.
	const child = "QUOTA_TEST_WARNING_CHILD"
	if os.Getenv(child) == "1" {
		gate := &quota.SpawnGate{Path: filepath.Join(t.TempDir(), "quota.json")}
		reasons := make(map[string]bool)
		for _, malformed := range []string{"[", "!", "true"} {
			if err := os.WriteFile(gate.Path, []byte(malformed), 0600); err != nil {
				t.Fatal(err)
			}
			decision := gate.AllowSpawn("claude-opus-4-8")
			if !decision.Allowed || decision.Evaluated {
				t.Fatalf("invalid reading treated as measured: %+v", decision)
			}
			reasons[decision.Reason] = true
		}
		if len(reasons) != 3 {
			t.Fatalf("fixture needs three different diagnostics, got %v", reasons)
		}
		gate.AllowSpawn("unmapped-local-model")
		return
	}

	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
	home := t.TempDir()
	cmd.Env = []string{child + "=1", "HOME=" + home, "TMPDIR=" + home}
	var warnings strings.Builder
	cmd.Stderr = &warnings
	if output, err := cmd.Output(); err != nil {
		t.Fatalf("run warning checks: %v\n%s\n%s", err, output, warnings.String())
	}
	got := warnings.String()
	if strings.Count(got, "quota guardrail:") != 2 || strings.Count(got, "unmapped-local-model") != 1 {
		t.Fatalf("want one warning for all parse failures and one for an unmapped model, got:\n%s", got)
	}
}

// A measured verdict — either direction — must report Evaluated, so callers
// can distinguish evidence from absence of evidence.
func TestSpawnGateMarksMeasuredVerdictsEvaluated(t *testing.T) {
	now := time.Now()
	healthy := publish(t, now, provider("openai", 80, nil))
	if got := (&quota.SpawnGate{Path: healthy, Now: func() time.Time { return now }}).AllowSpawn("gpt-5.5-pro"); !got.Evaluated {
		t.Error("a healthy measured pass must report Evaluated")
	}
}

// One file carries several plans, and each was sampled at its own time. A plan
// whose sample has run out must not go on halting or passing launches on the
// strength of the dashboard around it.
func TestSpawnGateExpiresEachPlanOnItsOwnClock(t *testing.T) {
	sampled := time.Now()
	anthropic, openai := provider("anthropic", 0, nil), provider("openai", 0, nil)
	anthropic.UpdatedAt, openai.UpdatedAt = sampled.Add(-14*time.Minute), sampled
	path := publish(t, sampled, anthropic, openai)

	for _, tc := range []struct {
		after     time.Duration
		model     string
		allowed   bool
		evaluated bool
	}{
		{0, "claude-opus", false, true},
		{2 * time.Minute, "claude-opus", true, false},
		{2 * time.Minute, "gpt-6", false, true},
		{-time.Second, "gpt-6", true, false},
	} {
		var warned string
		gate := &quota.SpawnGate{
			Path: path,
			Now:  func() time.Time { return sampled.Add(tc.after) },
			Warn: func(msg string) { warned = msg },
		}
		got := gate.AllowSpawn(tc.model)
		if got.Allowed != tc.allowed || got.Evaluated != tc.evaluated {
			t.Errorf("%s after %s: allowed %t, evaluated %t (%s)", tc.model, tc.after, got.Allowed, got.Evaluated, got.Reason)
		}
		if want := map[bool]string{true: "16m0s old", false: "in the future"}[tc.after > 0]; !tc.evaluated && !strings.Contains(warned, want) {
			t.Errorf("%s after %s passed unchecked without saying why: %q", tc.model, tc.after, warned)
		}
	}
}

// A refusal lasts until the window behind it resets. From then on the plan is
// judged by the windows that are still running, or not at all.
func TestSpawnGateRejudgesAPlanWhenItsWindowResets(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	session := quota.Window{ID: "session", Label: "Session", RemainingPercent: 0, UsedPercent: 100, ResetAt: now.Add(time.Minute)}
	weekly := func(remaining float64) quota.Window {
		return quota.Window{ID: "weekly", Label: "Weekly", RemainingPercent: remaining, UsedPercent: 100 - remaining, ResetAt: now.Add(72 * time.Hour)}
	}
	for _, tc := range []struct {
		name               string
		windows            []quota.Window
		pace               *quota.Pace
		allowed, evaluated bool
	}{
		{"nothing else to go by", []quota.Window{session}, nil, true, false},
		{"week has room", []quota.Window{session, weekly(60)}, nil, true, true},
		{"week is used up too", []quota.Window{session, weekly(1)}, nil, false, true},
		{"burn rate of the old window", []quota.Window{session, weekly(18)}, burning("session"), true, true},
		{"burn rate of the week", []quota.Window{session, weekly(18)}, burning("weekly"), false, true},
		{"burn rate of an unnamed window", []quota.Window{session, weekly(18)}, burning(""), true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := publish(t, now, quota.ProviderQuota{
				Family: "openai", SourceID: "codex", Availability: quota.AvailabilityOK, Windows: tc.windows, Pace: tc.pace,
			})
			at := now
			gate := &quota.SpawnGate{Path: path, Now: func() time.Time { return at }, Warn: func(string) {}}
			if got := gate.AllowSpawn("gpt-6"); got.Allowed {
				t.Fatalf("an empty session window was let through: %s", got.Reason)
			}
			at = now.Add(2 * time.Minute)
			got := gate.AllowSpawn("gpt-6")
			if got.Allowed != tc.allowed || got.Evaluated != tc.evaluated {
				t.Fatalf("allowed %t, evaluated %t (%s)", got.Allowed, got.Evaluated, got.Reason)
			}
			if !got.Allowed && !got.ResetsAt.Equal(now.Add(72*time.Hour)) {
				t.Errorf("refusal points at %s, not at the week's reset", got.ResetsAt)
			}
		})
	}
}

// A burn rate can end before the window that has the least left. A refusal that
// rests on it ends with it.
func TestSpawnGateForgetsABurnRateWithItsWindow(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	for name, tc := range map[string]struct {
		session quota.Window
		pace    string
		allowed bool
	}{
		"its window resets":        {quota.Window{ResetAt: now.Add(time.Minute)}, "session", true},
		"its window still runs":    {quota.Window{ResetAt: now.Add(time.Hour)}, "session", false},
		"it was the week's":        {quota.Window{ResetAt: now.Add(time.Minute)}, "weekly", false},
		"nobody said whose it was": {quota.Window{ResetAt: now.Add(time.Minute)}, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			tc.session.ID, tc.session.Label, tc.session.RemainingPercent, tc.session.UsedPercent = "session", "Session", 60, 40
			path := publish(t, now, quota.ProviderQuota{
				Family: "openai", SourceID: "codex", Availability: quota.AvailabilityOK, UpdatedAt: now, Pace: burning(tc.pace),
				Windows: []quota.Window{tc.session, {ID: "weekly", Label: "Weekly", RemainingPercent: 18, UsedPercent: 82, ResetAt: now.Add(72 * time.Hour)}},
			})
			at := now
			gate := &quota.SpawnGate{Path: path, Now: func() time.Time { return at }, Warn: func(string) {}}
			if got := gate.AllowSpawn("gpt-6"); got.Allowed {
				t.Fatalf("18%% left and burning fast was let through: %s", got.Reason)
			}
			at = now.Add(2 * time.Minute)
			if got := gate.AllowSpawn("gpt-6"); got.Allowed != tc.allowed || !got.Evaluated {
				t.Errorf("allowed %t, evaluated %t (%s)", got.Allowed, got.Evaluated, got.Reason)
			}
		})
	}
}

// When both windows are overspent, the week's burn rate still counts after the
// session's has ended.
func TestSpawnGateFallsBackToTheOtherBurnRate(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	both := burning("session")
	both.Others = []*quota.Pace{{Window: "weekly", DeltaPercent: 30, Summary: "week runs out in 9h"}}
	path := publish(t, now, quota.ProviderQuota{
		Family: "openai", SourceID: "codex", Availability: quota.AvailabilityOK, UpdatedAt: now, Pace: both,
		Windows: []quota.Window{
			{ID: "session", Label: "Session", RemainingPercent: 60, UsedPercent: 40, ResetAt: now.Add(time.Minute)},
			{ID: "weekly", Label: "Weekly", RemainingPercent: 18, UsedPercent: 82, ResetAt: now.Add(72 * time.Hour)},
		},
	})
	gate := &quota.SpawnGate{Path: path, Now: func() time.Time { return now.Add(2 * time.Minute) }, Warn: func(string) {}}
	if got := gate.AllowSpawn("gpt-6"); got.Allowed || !strings.Contains(got.Reason, "week runs out in 9h") {
		t.Errorf("allowed %t: %s", got.Allowed, got.Reason)
	}
}

func burning(window string) *quota.Pace {
	pace := overspending()
	pace.Window = window
	return pace
}

// Two sources can feed one family, each with its own sample time. When the
// sample behind the verdict runs out, the other source's still counts.
func TestSpawnGateFallsBackToTheFresherSource(t *testing.T) {
	now := time.Now()
	reset := now.Add(72 * time.Hour)
	for _, tc := range []struct {
		remaining float64
		allowed   bool
	}{{40, true}, {1, false}} {
		source := func(id string, age time.Duration, remaining float64) quota.ProviderQuota {
			return quota.ProviderQuota{
				Family: "gemini", SourceID: id, Availability: quota.AvailabilityOK, UpdatedAt: now.Add(-age),
				Windows: []quota.Window{{ID: "weekly", Label: id + " weekly", RemainingPercent: remaining, ResetAt: reset}},
			}
		}
		path := publish(t, now, source("gemini", 14*time.Minute, 0), source("antigravity", 0, tc.remaining))
		at := now
		gate := &quota.SpawnGate{Path: path, Now: func() time.Time { return at }, Warn: func(string) {}}
		if got := gate.AllowSpawn("gemini-3"); got.Allowed {
			t.Fatalf("a used-up daily window was let through: %s", got.Reason)
		}
		at = now.Add(2 * time.Minute)
		if got := gate.AllowSpawn("gemini-3"); got.Allowed != tc.allowed || !got.Evaluated {
			t.Errorf("%.0f%% on the fresher source: allowed %t, evaluated %t (%s)", tc.remaining, got.Allowed, got.Evaluated, got.Reason)
		}
	}
}

// A verdict that is judged again keeps to the floors it was published with.
func TestSpawnGateRejudgesByThePublishedPolicy(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	for floor, allowed := range map[float64]bool{0: true, 10: false} {
		p := quota.ProviderQuota{Family: "openai", SourceID: "codex", Availability: quota.AvailabilityOK, UpdatedAt: now, Windows: []quota.Window{
			{ID: "session", Label: "Session", RemainingPercent: 0, ResetAt: now.Add(time.Minute)},
			{ID: "weekly", Label: "Weekly", RemainingPercent: 8, ResetAt: now.Add(72 * time.Hour)},
		}}
		snapshot := snapshotAt(now, p)
		meter := quota.New(quota.Options{Reader: &stubReader{snapshot: snapshot}, RefreshInterval: -1, Now: func() time.Time { return now }})
		if _, err := meter.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "latest.json")
		breaker := quota.NewBreaker(meter, quota.BreakerPolicy{HaltBelowRemainingPercent: floor})
		if err := quota.WriteStateFile(path, quota.BuildState(snapshot, meter, breaker, now)); err != nil {
			t.Fatal(err)
		}
		gate := &quota.SpawnGate{Path: path, Now: func() time.Time { return now.Add(2 * time.Minute) }, Warn: func(string) {}}
		if got := gate.AllowSpawn("gpt-6"); got.Allowed != allowed || !got.Evaluated {
			t.Errorf("halt floor %.0f%%: allowed %t, evaluated %t (%s)", floor, got.Allowed, got.Evaluated, got.Reason)
		}
	}
}
