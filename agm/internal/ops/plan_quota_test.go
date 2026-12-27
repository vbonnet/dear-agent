package ops

import (
	"context"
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
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv(quota.SpawnGateOverrideEnvVar, "")
	t.Setenv("CODEX_HOME", t.TempDir())
	path, err := quota.DefaultStateFilePath()
	if err != nil {
		t.Fatal(err)
	}
	err = quota.WriteStateFile(path, &quota.State{Version: quota.StateFileVersion, GeneratedAt: time.Now(), Providers: []quota.ProviderState{{Family: family, Readable: true, BreakerState: "open", Reason: "empty"}}})
	if err != nil {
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

func TestEmptyPlanResume(t *testing.T) {
	emptyPlan(t, "openai")
	_, _, _, e := prepareResumeLaunch(&createMockStorage{}, &manifest.Manifest{}, "codex-cli", ResumeSessionHealth{})
	wantRefusal(t, e)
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
// reset, even in a file that was written just now. The launch goes ahead, and
// says that nobody checked.
func TestExpiredEmptyPlanWarnsAndAllows(t *testing.T) {
	now := time.Now()
	reset := now.Add(-time.Minute)
	for name, tc := range map[string]struct {
		plan quota.ProviderState
		want string
	}{
		"old sample":   {quota.ProviderState{UpdatedAt: now.Add(-16 * time.Minute)}, "past the 15m0s limit"},
		"window reset": {quota.ProviderState{UpdatedAt: now, ResetsAt: &reset}, "since its window reset"},
	} {
		t.Run(name, func(t *testing.T) {
			emptyPlan(t, "openai")
			path, err := quota.DefaultStateFilePath()
			if err != nil {
				t.Fatal(err)
			}
			tc.plan.Family, tc.plan.Readable, tc.plan.BreakerState = "openai", true, "open"
			if err := quota.WriteStateFile(path, &quota.State{Version: quota.StateFileVersion, GeneratedAt: now, Providers: []quota.ProviderState{tc.plan}}); err != nil {
				t.Fatal(err)
			}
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

func TestEmptyPlanUsesHarnessForPartnerModel(t *testing.T) {
	emptyPlan(t, "gemini")
	wantRefusal(t, CheckPlanQuota("agy", "claude-opus-4.6-thinking"))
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
