package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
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
	const sibling = `{"session_id":"other","hook_event_name":"Stop","stop_hook_active":false}`
	if got := run(sibling, bad); got.Decision != "block" {
		t.Fatalf("another session lost its first warning: %+v", got)
	}
	if got := review("/repo", strings.NewReader(`{"hook_event_name":"UserPromptSubmit","session_id":"s"}`), nil); got != (response{}) {
		t.Fatalf("prompt reset: %+v", got)
	}
	if got := run(sibling, bad); got.Decision != "" {
		t.Fatalf("a prompt in a different session reset this one: %+v", got)
	}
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
	t.Setenv("XDG_CACHE_HOME", "")
	for _, active := range []string{"true", "false", "false"} {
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
	gittest.InitRepo(t, project)
	gittest.InitRepo(t, other)
	gittest.Run(t, project, "worktree", "add", worktree)
	alias := filepath.Join(dir, "alias")
	if err := os.Symlink(project, alias); err != nil {
		t.Fatal(err)
	}
	bad := specguard.Result{Decision: specguard.DecisionBlock}
	stop := func(event, cwd string) (checked string, blocked bool) {
		data, err := json.Marshal(map[string]any{"hook_event_name": event, "session_id": "s", "stop_hook_active": false, "cwd": cwd})
		if err != nil {
			t.Fatal(err)
		}
		out := review(alias, strings.NewReader(string(data)), func(root string) specguard.Result {
			checked = root
			return bad
		})
		return checked, out.Decision == "block"
	}
	for _, tc := range []struct {
		cwd, want string
		block     bool
	}{
		{project, project, true}, {worktree, worktree, true}, {other, project, false}, {dir, project, false}, {"", project, false},
	} {
		if got, blocked := stop("Stop", tc.cwd); got != tc.want || blocked != tc.block {
			t.Errorf("cwd %q checked %q, blocked=%t, want %q, blocked=%t", tc.cwd, got, blocked, tc.want, tc.block)
		}
	}
	// A prompt sent from the checkout also starts the worktree afresh.
	if got := review(project, strings.NewReader(`{"hook_event_name":"UserPromptSubmit","session_id":"s"}`), nil); got != (response{}) {
		t.Fatal(got)
	}
	for _, cwd := range []string{project, worktree} {
		if _, blocked := stop("Stop", cwd); !blocked {
			t.Errorf("no feedback for %s after a new prompt", cwd)
		}
	}
}

func TestFeedbackListsABoundedBatch(t *testing.T) {
	findings := []specguard.Finding{{Message: "no path"}}
	for i := range 6 {
		findings = append(findings, specguard.Finding{Code: "c", Path: fmt.Sprintf("p%d", i), Message: strings.Repeat("m", 9000)})
	}
	got := describe(findings)
	if !strings.Contains(got, "\n- no path\n- p0: m") || !strings.HasSuffix(got, "m (c)\n2 more not shown.") || strings.Contains(got, "p4") || len(got) > 4096 {
		t.Errorf("%d bytes: %s", len(got), got)
	}
}

func TestStopReadsTheIndexOfARealRepository(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	repo := gittest.NewRepo(t)
	// Each step writes one file, stages it if asked, and stops the session.
	for _, step := range []struct{ file, text, stage, want string }{
		{"notes.txt", "unrelated\n", "add", ""},
		{"SPEC.md", "# Broken\n", "add", "(missing-"},
		{"SPEC.md", "# Repaired\n", "status", "(dirty-governed-worktree)"},
	} {
		if err := os.WriteFile(filepath.Join(repo, step.file), []byte(step.text), 0o600); err != nil {
			t.Fatal(err)
		}
		gittest.Run(t, repo, step.stage, step.file)
		got := review(repo, strings.NewReader(`{"session_id":"s","hook_event_name":"Stop","stop_hook_active":false}`), evaluateStaged)
		if (got.Decision == "block") != (step.want != "") || !strings.Contains(got.Reason, step.want) {
			t.Fatalf("%+v: %+v", step, got)
		}
	}
	saved, err := os.ReadFile(filepath.Join(repo, "SPEC.md"))
	if staged := gittest.Run(t, repo, "show", ":SPEC.md"); err != nil || string(saved) != "# Repaired\n" || strings.TrimSpace(staged) != "# Broken" {
		t.Fatalf("the hook changed the files: staged %q, saved %q, %v", staged, saved, err)
	}
}
