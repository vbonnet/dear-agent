package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestList(t *testing.T) {
	const retroStart = "**Retro:** 1 of 5 steps failed."
	const retroEnd = "- **Improve (small, docs):** say where the config lives."
	const retro = retroStart + "\n" + retroEnd
	const step = `{"type":"response_item","payload":{"type":"function_call_output","call_id":"a","output":"Exit code: 1\nOutput:\n"}}`
	now := time.Now()
	home := filepath.Join(t.TempDir(), "team[1]")
	write := func(path string, age time.Duration, record ...string) {
		t.Helper()
		path = filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.Join(record, "\n")), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	stamped := func(age time.Duration, line string) string {
		return strings.Replace(line, "{", `{"timestamp":"`+now.Add(-age).Format(time.RFC3339)+`",`, 1)
	}
	// Either Antigravity log can continue after the other stops inside the window.
	const failed = `{"step_index":1,"source":"MODEL","status":"ERROR","type":"VIEW_FILE"}`
	const retried = `{"step_index":2,"source":"MODEL","status":"DONE","type":"VIEW_FILE"}`
	const answered = `{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","content":"**Retro:** 1 of 2 steps failed."}`
	write(".gemini/antigravity-cli/brain/a/.system_generated/logs/transcript.jsonl", 12*time.Hour, failed)
	write(".gemini/antigravity-cli/brain/a/.system_generated/logs/transcript_full.jsonl", 11*time.Hour, failed, retried, answered)
	write(".gemini/antigravity-cli/brain/a2/.system_generated/logs/transcript_full.jsonl", 12*time.Hour, failed)
	write(".gemini/antigravity-cli/brain/a2/.system_generated/logs/transcript.jsonl", 10*time.Hour, failed, retried)
	write(".gemini/antigravity-cli/brain/b/.system_generated/logs/transcript.jsonl", 9*time.Hour,
		`{"step_index":1,"source":"MODEL","status":"ERROR","type":"VIEW_FILE","content":""}`)
	write(".gemini/antigravity-cli/brain/b/.system_generated/logs/transcript_full.jsonl", 9*time.Hour,
		`{"step_index":1,"source":"MODEL","status":"ERROR","type":"VIEW_FILE","content":"the same session"}`)
	write(".gemini/antigravity-cli/brain/c/.system_generated/logs/transcript_full.jsonl", 8*time.Hour+time.Minute,
		`{"step_index":1,"source":"MODEL","status":"ERROR","type":"VIEW_FILE","content":"only this file"}`)
	// The full record went on after the other one stopped, before the time that the list is about.
	write(".gemini/antigravity-cli/brain/d/.system_generated/logs/transcript.jsonl", 30*time.Hour,
		`{"step_index":1,"source":"MODEL","status":"ERROR","type":"VIEW_FILE","content":""}`)
	write(".gemini/antigravity-cli/brain/d/.system_generated/logs/transcript_full.jsonl", 8*time.Hour+time.Second,
		`{"step_index":1,"source":"MODEL","status":"ERROR","type":"VIEW_FILE","content":"both files"}`)
	write(".codex/sessions/2026/12/30/rollout-1.jsonl", 8*time.Hour, `{"type":"session_meta","payload":{"source":"cli"}}`, step)
	write(".codex/archived_sessions/rollout-2.jsonl", 7*time.Hour, `{"type":"session_meta","payload":{"source":"exec"}}`, step)
	write(".claude/projects/p/with.jsonl", 6*time.Hour, append(steps("a", 5, 1), says("It's in.\n\n"+retro))...)
	write(".claude/projects/p/killed.jsonl", 5*time.Hour, steps("a", 5, 0)...)
	write(".claude/projects/p/killed-later.jsonl", 4*time.Hour,
		join(steps("a", 5, 1), []string{says(retro)}, steps("b", 6, 0))...)
	write(".claude/projects/p/asked-later.jsonl", 3*time.Hour, // the retro is one message in two parts
		join(steps("a", 5, 1), []string{saysIn("m1", retroStart), saysIn("m1", retroEnd), saysIn("m2", "You're welcome.")},
			steps("b", 1, 0), []string{says("On line 12.")})...)
	write(".claude/projects/p/sdk.jsonl", 2*time.Hour,
		append(steps("a", 5, 1), says(retro), `{"type":"user","entrypoint":"sdk-cli"}`)...)
	write(".claude/projects/p/yesterday-too.jsonl", time.Hour,
		stamped(30*time.Hour, steps("a", 1, 1)[0]), stamped(30*time.Hour, says(retro)), stamped(time.Hour, steps("b", 1, 1)[0]))
	// Not listed: a subagent, a short look, and a session that nobody touched since.
	write(".codex/sessions/2026/12/30/rollout-3.jsonl", time.Hour,
		`{"type":"session_meta","payload":{"source":{"subagent":{"thread_spawn":{"depth":1}}}}}`, step)
	write(".claude/projects/p/look.jsonl", time.Hour, steps("a", 1, 0)...)
	write(".claude/projects/p/old.jsonl", 30*time.Hour, steps("a", 5, 0)...)
	// A recent retro alone, or after a short look, is not recent real work.
	write(".claude/projects/p/retro-only.jsonl", time.Hour,
		stamped(30*time.Hour, steps("old", 1, 1)[0]), stamped(time.Hour, says(retro)))
	write(".claude/projects/p/short-retro.jsonl", time.Hour, steps("a", 1, 0)[0], says(retro))

	var stdout strings.Builder
	if err := list(&stdout, home, now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	retroLines := []string{
		"    " + retroStart,
		"    " + retroEnd,
	}
	want := slices.Concat( // parts of each line, the oldest session first
		[]string{
			"  Antigravity  1 of 2 steps failed  /",
			"    **Retro:** 1 of 2 steps failed.",
			"  Antigravity  1 of 2 steps failed  NO RETRO  ",
			"  Antigravity  1 of 1 steps failed  NO RETRO  ",
			"  Antigravity  1 of 1 steps failed  NO RETRO  ",
			"  Antigravity  1 of 1 steps failed  NO RETRO  ",
			"  Codex  1 of 1 steps failed  NO RETRO  ",
			"  Codex  1 of 1 steps failed  (a program read the answer)  NO RETRO  ",
			"  Claude Code  1 of 5 steps failed  /",
		}, retroLines,
		[]string{
			"  Claude Code  0 of 5 steps failed  NO RETRO  ",
			"  Claude Code  1 of 11 steps failed  NO RETRO for the last 6 steps  ",
		}, retroLines,
		[]string{"  Claude Code  1 of 6 steps failed  /"}, retroLines,
		[]string{"  Claude Code  1 of 5 steps failed  (a program read the answer)  /"}, retroLines,
		[]string{
			"  Claude Code  1 of 1 steps failed  NO RETRO  ",
			"4 of 13 sessions with real work ended with a retro.",
		})
	if len(got) != len(want) {
		t.Fatalf("listed %d lines, want %d:\n%s", len(got), len(want), stdout.String())
	}
	for i := range want {
		if !strings.Contains(got[i], want[i]) {
			t.Errorf("line %d = %q, want it to hold %q", i+1, got[i], want[i])
		}
	}
}

func TestParseSince(t *testing.T) {
	if got, err := parseSince("36h"); err != nil || got != 36*time.Hour {
		t.Errorf("parseSince(36h) = %v, %v", got, err)
	}
	for _, value := range []string{"0", "0s", "-24h", "24", "yesterday", ""} {
		if got, err := parseSince(value); err == nil {
			t.Errorf("parseSince(%q) = %v, want an error", value, got)
		}
	}
}
