package main

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vbonnet/dear-agent/internal/specguard"
)

func TestClaudeFeedback(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	const stop = `{"session_id":"s","hook_event_name":"Stop","stop_hook_active":true}`
	run := func(input string, result specguard.Result) response {
		return review("/repo", strings.NewReader(input), func(string) specguard.Result { return result })
	}
	if got := run(stop, specguard.Result{Decision: specguard.DecisionAllow}); got != (response{}) {
		t.Fatal(got)
	}
	bad := specguard.Result{Decision: specguard.DecisionBlock, Findings: []specguard.Finding{{Path: "a/SPEC.md", Message: "missing link"}}}
	var blocks atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if got := run(stop, bad); got.Decision == "block" {
				blocks.Add(1)
				if !strings.Contains(got.Reason, "a/SPEC.md") || !strings.Contains(got.Reason, "missing link") {
					t.Error(got)
				}
			}
		})
	}
	wg.Wait()
	if blocks.Load() != 1 {
		t.Fatal(blocks.Load())
	}
	good := specguard.Result{Decision: specguard.DecisionReminder, SnapshotID: "new"}
	if got := run(stop, good); got.Decision != "block" || !strings.Contains(got.Reason, "write-spec/SKILL.md") {
		t.Fatal(got)
	}
	if got := run(stop, bad); got.Decision != "" {
		t.Fatal(got)
	}
	run(`{"hook_event_name":"UserPromptSubmit","session_id":"s"}`, good)
	if got := run(stop, bad); got.Decision != "block" {
		t.Fatal(got)
	}
}

func TestInvalidInputYieldsBeforeEvaluation(t *testing.T) {
	for _, input := range []string{"{}", "null", strings.Repeat(" ", 1<<20) + "{}"} {
		if got := review("/repo", strings.NewReader(input), nil); got.Decision != "" || got.SystemMessage == "" {
			t.Fatal(got)
		}
	}
}

func TestUnavailableStateYieldsOnlyOnContinuation(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "relative")
	for _, active := range []string{"false", "true"} {
		data := `{"session_id":"s","hook_event_name":"SubagentStop","stop_hook_active":` + active + "}"
		got := review("/repo", strings.NewReader(data), func(string) specguard.Result {
			return specguard.Result{Decision: specguard.DecisionReminder}
		})
		if (got.Decision == "block") != (active == "false") {
			t.Fatal(active, got)
		}
	}
}

func TestStopChecksTheWorktreeInUse(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project, worktree, other := filepath.Join(dir, "project"), filepath.Join(dir, "worktree"), filepath.Join(dir, "other")
	for _, args := range [][]string{
		{"init", "-q", project},
		{"-C", project, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "first"},
		{"-C", project, "worktree", "add", "-q", worktree},
		{"init", "-q", other},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	bad := specguard.Result{Decision: specguard.DecisionBlock}
	stop := func(event, cwd string) (checked string, blocked bool) {
		data, err := json.Marshal(map[string]any{"hook_event_name": event, "session_id": "s", "stop_hook_active": false, "cwd": cwd})
		if err != nil {
			t.Fatal(err)
		}
		out := review(project, strings.NewReader(string(data)), func(root string) specguard.Result {
			checked = root
			return bad
		})
		return checked, out.Decision == "block"
	}
	for _, tc := range []struct{ cwd, want string }{
		{project, project}, {worktree, worktree}, {other, project}, {dir, project}, {"", project},
	} {
		if got, _ := stop("Stop", tc.cwd); got != tc.want {
			t.Errorf("cwd %q checked %q, want %q", tc.cwd, got, tc.want)
		}
	}
	// A prompt sent from the checkout also starts the worktree afresh.
	stop("UserPromptSubmit", project)
	for _, cwd := range []string{project, worktree} {
		if _, blocked := stop("Stop", cwd); !blocked {
			t.Errorf("no feedback for %s after a new prompt", cwd)
		}
	}
}
