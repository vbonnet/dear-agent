package ops

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/agysession"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/session"
	"github.com/vbonnet/dear-agent/pkg/llm/quota"
)

func emptyPlan(t *testing.T, family string) {
	t.Helper()
	savedPlans(t, time.Now(), quota.ProviderState{Family: family, Readable: true, BreakerState: "open", Reason: "empty"})
}

func savedPlans(t *testing.T, at time.Time, plans ...quota.ProviderState) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv(quota.SpawnGateOverrideEnvVar, "")
	t.Setenv("CODEX_HOME", t.TempDir())
	path, err := quota.DefaultStateFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := quota.WriteStateFile(path, &quota.State{Version: quota.StateFileVersion, GeneratedAt: at, Providers: plans}); err != nil {
		t.Fatal(err)
	}
}

func wantRefusal(t *testing.T, e error) {
	t.Helper()
	if e == nil || !strings.Contains(e.Error(), "quota") {
		t.Fatalf("expected quota refusal, got %v", e)
	}
}

func TestEmptyPlanCreate(t *testing.T) {
	for _, surface := range []string{CreateSurfaceCLI, CreateSurfaceMCP, ""} {
		t.Run("caller-"+surface, func(t *testing.T) {
			emptyPlan(t, "anthropic")
			rt := &createTestRuntime{launch: func(context.Context, HarnessLaunchSpec) (CreateSessionLaunchResult, error) {
				t.Fatal("started on empty plan")
				return CreateSessionLaunchResult{}, nil
			}}
			opCtx := &OpContext{Tmux: session.NewMockTmux(), Storage: &createMockStorage{}, CreationRuntime: rt}
			req := &CreateSessionRequest{
				Cwd: t.TempDir(), Title: "test", Prompt: "check", Harness: "claude-code",
				Caller: CreateSessionCaller{Surface: surface},
			}
			_, e := CreateSessionWithContext(t.Context(), opCtx, req)
			wantRefusal(t, e)
		})
	}
}

func TestEmptyPlanFallback(t *testing.T) {
	emptyPlan(t, "openai")
	tracker := successfulCreateTestAgyIdentityTracker()
	tracker.discover = func(context.Context, string, string) (*agysession.Metadata, error) {
		return nil, agysession.ErrConversationNotFound
	}
	var attempts []string
	rt := &createTestRuntime{launch: func(_ context.Context, s HarnessLaunchSpec) (CreateSessionLaunchResult, error) {
		attempts = append(attempts, s.Harness)
		return CreateSessionLaunchResult{}, nil
	}}
	_, e := CreateSessionRouted(t.Context(), &OpContext{Tmux: session.NewMockTmux(), Storage: &createMockStorage{}, CreationRuntime: rt, AgyCreateIdentityTracker: tracker}, &CreateSessionRequest{Cwd: t.TempDir(), Title: "test", Prompt: "check", Harness: "agy", Model: "3.5-flash-low", FallbackHarness: "codex-cli", SkipCodexRemoteControl: true})
	if strings.Join(attempts, ",") != "agy" {
		t.Fatalf("attempts %v", attempts)
	}
	wantRefusal(t, e)
}

func TestThrottledPlanAllowsFirstLaunch(t *testing.T) {
	savedPlans(t, time.Now(), quota.ProviderState{
		Family: "openai", Readable: true, BreakerState: string(quota.BreakerThrottled), RemainingPercent: 12,
	})
	var out strings.Builder
	if err := checkPlanQuota("codex-cli", "", &out); err != nil || out.Len() != 0 {
		t.Fatalf("first launch with quota remaining: %v, warning %q", err, out.String())
	}
}

func TestMissingPlanWarnsAndAllows(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv(quota.SpawnGateOverrideEnvVar, "")
	var out strings.Builder
	if err := checkPlanQuota("codex-cli", "", &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "without checking openai quota") {
		t.Fatal(out.String())
	}
}

// An empty plan stops counting when its own sample is too old or its window has
// reset, even in a file that was written just now, and when nothing says how old
// it is. The launch goes ahead, and says that nobody checked.
func TestExpiredEmptyPlanWarnsAndAllows(t *testing.T) {
	now := time.Now()
	reset := now.Add(-time.Minute)
	for name, tc := range map[string]struct {
		written time.Time
		plan    quota.ProviderState
		want    string
	}{
		"old sample":    {now, quota.ProviderState{UpdatedAt: now.Add(-16 * time.Minute)}, "past the 15m0s limit"},
		"window reset":  {now, quota.ProviderState{UpdatedAt: now, ResetsAt: &reset}, "since its window reset"},
		"undated":       {time.Time{}, quota.ProviderState{}, "no generation time"},
		"future sample": {now, quota.ProviderState{UpdatedAt: now.Add(time.Hour)}, "dated in the future"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.plan.Family, tc.plan.Readable, tc.plan.BreakerState = "openai", true, "open"
			savedPlans(t, tc.written, tc.plan)
			var out strings.Builder
			if err := checkPlanQuota("codex-cli", "", &out); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), tc.want) {
				t.Errorf("warning %q doesn't mention %q", out.String(), tc.want)
			}
		})
	}
}

// Pi and OpenCode can run on an API key, so no empty subscription stops them.
func TestEmptyPlansDoNotStopHarnessesWithoutOne(t *testing.T) {
	var empty []quota.ProviderState
	for _, family := range []string{"anthropic", "openai", "gemini"} {
		empty = append(empty, quota.ProviderState{Family: family, Readable: true, BreakerState: "open", Reason: "empty"})
	}
	savedPlans(t, time.Now(), empty...)
	for harness, model := range map[string]string{"pi-cli": "sonnet", "opencode-cli": "glm-5.2"} {
		if err := CheckPlanQuota(harness, model); err != nil {
			t.Errorf("%s: %v", harness, err)
		}
	}
	wantRefusal(t, CheckPlanQuota("claude-code", "sonnet"))
}

type dashboard string

func (d dashboard) Read(context.Context) (*quota.Snapshot, error) {
	return quota.ParseCodexBarDashboard([]byte(d), nil)
}

// Antigravity runs Claude and GPT models on the Google plan and counts them
// apart from its Gemini ones. Each launch is judged by the budget its model
// draws on, and an empty Claude or ChatGPT plan is no reason to stop it.
func TestAGYLaunchUsesItsModelsBudget(t *testing.T) {
	// AGY maps the "sonnet" tier to Gemini Flash and "opus" to Claude.
	partner := map[string]bool{
		"": false, "sonnet": false, "3.1-pro-high": false, "Gemini 3.5 Flash (High)": false,
		"claude-opus-4.6-thinking": true, "opus": true, "gpt-oss-120b-medium": true,
	}
	for _, left := range []struct{ gemini, partner int }{{0, 70}, {70, 0}, {70, 70}, {0, 0}} {
		now := time.Now().UTC()
		meter := quota.New(quota.Options{RefreshInterval: -1, Reader: dashboard(fmt.Sprintf(`{"schemaVersion":1,"generatedAt":%q,"providers":[
			{"id":"claude","enabled":true,"windows":[{"label":"Weekly","remainingPercent":0}]},
			{"id":"codex","enabled":true,"windows":[{"label":"Weekly","remainingPercent":0}]},
			{"id":"antigravity","enabled":true,"windows":[{"label":"Gemini weekly","remainingPercent":%d},{"label":"Claude/GPT weekly","remainingPercent":%d}]}]}`,
			now.Format(time.RFC3339), left.gemini, left.partner))})
		snapshot, err := meter.Refresh(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		savedPlans(t, now, quota.BuildState(snapshot, meter, quota.NewBreaker(meter, quota.BreakerPolicy{}), now).Providers...)
		for model, isPartner := range partner {
			room := left.gemini
			if isPartner {
				room = left.partner
			}
			var out strings.Builder
			if err := checkPlanQuota("agy", model, &out); (err != nil) != (room == 0) || out.Len() > 0 {
				t.Errorf("%+v, model %q: %v %s", left, model, err, out.String())
			}
		}
	}
	// A dashboard without that budget says nothing about it.
	emptyPlan(t, "gemini")
	var out strings.Builder
	if err := checkPlanQuota("agy", "opus", &out); err != nil || !strings.Contains(out.String(), quota.PartnerFamily) {
		t.Errorf("unmeasured budget: %v %q", err, out.String())
	}
}

func TestEmptyPlanBlocksBeforeCodexThread(t *testing.T) {
	emptyPlan(t, "openai")
	t.Setenv("AGM_CODEX_REMOTE_CONTROL", "1")
	ctx := &OpContext{
		Tmux: session.NewMockTmux(), Storage: &createMockStorage{},
		CodexThreadCreator: func(context.Context, string, string, string) (*manifest.Codex, error) {
			t.Fatal("created Codex thread")
			return nil, nil
		},
	}
	_, err := CreateSessionWithContext(t.Context(), ctx, &CreateSessionRequest{Cwd: t.TempDir(), Title: "test", Prompt: "check", Harness: "codex-cli"})
	wantRefusal(t, err)
}
