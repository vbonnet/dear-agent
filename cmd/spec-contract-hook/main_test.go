package main

import (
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
		return review("/repo", strings.NewReader(input), func() specguard.Result { return result })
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
		got := review("/repo", strings.NewReader(data), func() specguard.Result {
			return specguard.Result{Decision: specguard.DecisionReminder}
		})
		if (got.Decision == "block") != (active == "false") {
			t.Fatal(active, got)
		}
	}
}
