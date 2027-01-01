package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// steps returns the record lines of n tool calls, of which the first failed
// ones failed. IDs start with prefix, so that two groups never clash.
func steps(prefix string, n, failed int) []string {
	lines := make([]string, 0, n)
	for i := range n {
		lines = append(lines, fmt.Sprintf(
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"%s%d","is_error":%t}]}}`,
			prefix, i, i < failed))
	}
	return lines
}

func says(text string) string {
	content, err := json.Marshal(text)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf(`{"type":"assistant","message":{"content":%s}}`, content)
}

// saysIn is a part of a message, which Claude Code writes on a line of its own.
func saysIn(message, text string) string {
	return strings.Replace(says(text), `"message":{`, `"message":{"id":"`+message+`",`, 1)
}

// stop runs the hook for a session that ends with last, and returns what it
// tells the agent, or "" when it lets the agent stop.
func stop(t *testing.T, record []string, last string, extra map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(record, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	input := map[string]any{"hook_event_name": "Stop", "transcript_path": path, "last_assistant_message": last}
	maps.Copy(input, extra)
	stdin, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	var stdout strings.Builder
	if err := run(strings.NewReader(string(stdin)), &stdout); err != nil {
		t.Fatal(err)
	}
	if stdout.Len() == 0 {
		return ""
	}
	var answer struct{ Decision, Reason string }
	if err := json.Unmarshal([]byte(stdout.String()), &answer); err != nil {
		t.Fatalf("the hook answered %q: %v", stdout.String(), err)
	}
	if answer.Decision != "block" || answer.Reason == "" {
		t.Fatalf("answer = %+v, want a block with a reason", answer)
	}
	return answer.Reason
}

func join(groups ...[]string) []string {
	var all []string
	for _, group := range groups {
		all = append(all, group...)
	}
	return all
}

func TestStop(t *testing.T) {
	const retro = "It's in.\n\n**Retro:** 2 of 8 steps failed.\n- **What broke:** a flaky test."
	tests := []struct {
		name   string
		record []string
		last   string
		extra  map[string]any
		want   string // part of what the agent is told; empty lets it stop
	}{
		{name: "work without a retro", record: steps("a", 8, 2), last: "All done.", want: "2 of 8 steps failed"},
		{name: "clean work without a retro", record: steps("a", 5, 0), last: "All done.", want: "0 of 5 steps failed"},
		{name: "a short look that failed", record: steps("a", 1, 1), last: "I couldn't.", want: "1 of 1 steps failed"},
		{name: "a short look", record: steps("a", 4, 0), last: "It's on line 12."},
		{name: "only talk", last: "Good question."},
		{name: "a retro with the right count", record: steps("a", 8, 2), last: retro},
		{name: "wrong total", record: steps("a", 8, 2), last: "Retro: 2 of 1 steps failed.", want: "2 of 8 steps failed"},
		{name: "right total with article", record: steps("a", 8, 2), last: "Retro: 2 of the 8 steps failed."},
		{name: "a retro on a single step", record: steps("a", 1, 1), last: "I couldn't.\n\n**Retro:** 1 of 1 step failed."},
		{name: "a retro that is in the record already", record: append(steps("a", 8, 2), says(retro)), last: retro},
		{name: "a retro that hides failures", record: steps("a", 8, 3), last: retro, want: "3 of 8 steps failed"},
		{
			name:   "the right count in the answer, and a wrong one in the retro",
			record: steps("a", 8, 2),
			last:   "2 of 8 steps failed, and it's in.\n\n**Retro:** 0 of 8 steps failed.",
			want:   "2 of 8 steps failed",
		},
		{name: "a retro without a count", record: steps("a", 8, 3), last: "Done.\n\n## Retro\nAll went well.", want: "3 of 8 steps failed"},
		{name: "a clean retro without a count", record: steps("a", 8, 0), last: "Done.\n\nRetro: nothing to change."},
		{name: "talk about retros is no retro", record: steps("a", 8, 0), last: "The retro format changed.", want: "0 of 8 steps failed"},
		{
			name:   "steps count from the last retro on",
			record: join(steps("a", 8, 2), []string{says(retro)}, steps("b", 6, 1)),
			last:   "Second part done.",
			want:   "1 of 6 steps failed",
		},
		{
			name:   "nothing new since the last retro",
			record: join(steps("a", 8, 2), []string{says(retro)}, steps("b", 2, 0)),
			last:   "You're welcome.",
		},
		{
			name:   "a new retro that the record doesn't hold yet",
			record: append(steps("a", 8, 2), says(retro)),
			last:   "Looked it up.\n\n**Retro:** 0 of 0 steps failed.",
		},
		{
			name: "a message in parts, with a wrong count",
			record: append(steps("a", 8, 2),
				saysIn("m1", "It's in."), saysIn("m1", "**Retro:** 0 of 8 steps failed."), saysIn("m1", "Nothing to change.")),
			last: "It's in.\n**Retro:** 0 of 8 steps failed.\nNothing to change.",
			want: "2 of 8 steps failed",
		},
		{
			name: "a wrong count, and a second part that reads like a retro",
			record: append(steps("a", 8, 2),
				saysIn("m1", "**Retro:** 0 of 8 steps failed."), saysIn("m1", "Retro: nothing to change.")),
			last: "**Retro:** 0 of 8 steps failed.\nRetro: nothing to change.",
			want: "2 of 8 steps failed",
		},
		{
			name: "a message in parts, with the right count",
			record: append(steps("a", 8, 2),
				saysIn("m1", "**Retro:** 2 of 8 steps failed."), saysIn("m1", "- **What broke:** a flaky test.")),
			last: "**Retro:** 2 of 8 steps failed.- **What broke:** a flaky test.",
		},
		{
			name:   "a wrong count, when the record holds only the first part so far",
			record: append(steps("a", 8, 2), saysIn("m1", "**Retro:** 0 of 8 steps failed.")),
			last:   "**Retro:** 0 of 8 steps failed.\nNothing to change.",
			want:   "2 of 8 steps failed",
		},
		{
			name:   "the right count, when the record holds only the first part so far",
			record: append(steps("a", 8, 2), saysIn("m1", "**Retro:** 2 of 8 steps failed.")),
			last:   "**Retro:** 2 of 8 steps failed.\n- **What broke:** a flaky test.",
		},
		{
			name:   "work after a retro, with no message in the record",
			record: join(steps("a", 8, 2), []string{says(retro)}, steps("b", 6, 0)),
			want:   "0 of 6 steps failed",
		},
		{
			name:   "an answer after a wrong retro, with the last message from the record",
			record: append(steps("a", 8, 2), says("**Retro:** 0 of 8 steps failed."), says("You're welcome.")),
		},
		{name: "the last message comes from the record", record: append(steps("a", 8, 2), says(retro)), last: ""},
		{name: "a question", record: steps("a", 8, 2), last: "The branch is merged. **Should I delete it?**"},
		{name: "a question with its choices", record: steps("a", 8, 2), last: "Should I delete it?\n\n1. **Yes**\n2. **No**"},
		{name: "a question before the result", record: steps("a", 8, 2), last: "Why did it fail? The disk was full.", want: "2 of 8 steps failed"},
		{name: "asked already", record: steps("a", 8, 2), last: "All done.", extra: map[string]any{"stop_hook_active": true}},
		{name: "a subagent", record: steps("a", 8, 2), last: "All done.", extra: map[string]any{"hook_event_name": "SubagentStop"}},
		{
			name:   "Codex",
			record: []string{`{"type":"session_meta","payload":{"source":"cli"}}`, `{"type":"response_item","payload":{"type":"function_call_output","call_id":"a","output":"Exit code: 1\nOutput:\n"}}`},
			last:   "All done.",
			want:   "1 of 1 steps failed",
		},
		{
			name:   "codex exec",
			record: []string{`{"type":"session_meta","payload":{"source":"exec"}}`, `{"type":"response_item","payload":{"type":"function_call_output","call_id":"a","output":"Exit code: 1\nOutput:\n"}}`},
			last:   "All done.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
			t.Setenv("DEAR_RETRO", "")
			got := stop(t, tt.record, tt.last, tt.extra)
			if tt.want == "" && got != "" {
				t.Fatalf("asked for %q, want the agent to stop", got)
			}
			if !strings.Contains(got, tt.want) {
				t.Fatalf("told %q, want it to name %q", got, tt.want)
			}
		})
	}
}

// An agent can stop to wait for a person without asking a question.
func TestStop_IsNoGoAhead(t *testing.T) {
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	t.Setenv("DEAR_RETRO", "")
	for name, last := range map[string]string{
		"no retro":    "The deploy is ready. Waiting for your yes.",
		"wrong count": "The deploy is ready. Waiting for your yes.\n\nRetro: all went well.",
	} {
		if got := stop(t, steps("a", 8, 2), last, nil); !strings.Contains(got, "Do no new work") {
			t.Errorf("%s: told %q, want it to rule out new work", name, got)
		}
	}
}

func TestStop_NamesBeadsWhereInstalled(t *testing.T) {
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	t.Setenv("DEAR_RETRO", "")
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	if got := stop(t, steps("a", 8, 2), "All done.", nil); strings.Contains(got, "beads") {
		t.Errorf("told %q, want no beads where they aren't installed", got)
	}
	if err := os.WriteFile(filepath.Join(bin, "bd"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := stop(t, steps("a", 8, 2), "All done.", nil); !strings.Contains(got, "beads") {
		t.Errorf("told %q, want it to ask for beads", got)
	}
}

func TestStop_CodexUnderRemoteControl(t *testing.T) {
	t.Setenv("DEAR_RETRO", "")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "sdk-cli")
	t.Setenv("CLAUDE_CODE_BRIDGE_SESSION_ID", "s")
	for _, source := range []string{"cli", "exec"} {
		record := []string{
			fmt.Sprintf(`{"type":"session_meta","payload":{"source":%q}}`, source),
			`{"type":"response_item","payload":{"type":"function_call_output","call_id":"a","output":"Exit code: 1\nOutput:\n"}}`,
		}
		got := stop(t, record, "All done.", nil)
		if (got != "") != (source == "cli") {
			t.Errorf("Codex source %q under Remote Control: got %q, want a prompt only for cli", source, got)
		}
	}
}

func TestStop_OneShotRuns(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		asks bool
	}{
		{name: "claude -p", env: map[string]string{"CLAUDE_CODE_ENTRYPOINT": "sdk-cli"}},
		{name: "Remote Control", env: map[string]string{"CLAUDE_CODE_ENTRYPOINT": "sdk-cli", "CLAUDE_CODE_BRIDGE_SESSION_ID": "s"}, asks: true},
		{name: "terminal", env: map[string]string{"CLAUDE_CODE_ENTRYPOINT": "cli"}, asks: true},
		{name: "switched off", env: map[string]string{"CLAUDE_CODE_ENTRYPOINT": "cli", "DEAR_RETRO": "0"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CLAUDE_CODE_BRIDGE_SESSION_ID", "")
			t.Setenv("DEAR_RETRO", "")
			for key, value := range tt.env {
				t.Setenv(key, value)
			}
			if got := stop(t, steps("a", 8, 2), "All done.", nil); (got != "") != tt.asks {
				t.Fatalf("told %q, want asks = %v", got, tt.asks)
			}
		})
	}
}

// A long session has most of its failures past the first few hundred lines, and
// one result can be larger than any fixed line limit.
func TestStop_CountsTheWholeSession(t *testing.T) {
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	t.Setenv("DEAR_RETRO", "")
	huge := fmt.Sprintf(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"huge","content":%q}]}}`,
		strings.Repeat("x", 3<<20))
	twice := steps("twice", 1, 1)
	record := join(steps("a", 1200, 0), []string{huge}, steps("b", 12, 12), twice, twice)
	if got := stop(t, record, "All done.", nil); !strings.Contains(got, "13 of 1214 steps failed") {
		t.Fatalf("told %q, want 13 of 1214", got)
	}
}

func TestStop_ProblemsLetTheAgentStop(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	t.Setenv("DEAR_RETRO", "")
	tests := []struct {
		name, stdin string
		reports     bool
	}{
		{"broken input", `{"hook_event_name":`, true},
		{"unreadable record", `{"hook_event_name":"Stop","transcript_path":"/nonexistent/session.jsonl"}`, true},
		{"no record", `{"hook_event_name":"Stop"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout strings.Builder
			err := run(strings.NewReader(tt.stdin), &stdout)
			if (err != nil) != tt.reports {
				t.Errorf("error = %v, want reports = %v", err, tt.reports)
			}
			if stdout.Len() != 0 {
				t.Errorf("the hook answered %q, want silence", stdout.String())
			}
		})
	}
}

func TestStop_OnlyCountsFinishedSteps(t *testing.T) {
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	t.Setenv("DEAR_RETRO", "")
	record := []string{
		`{"step_index":1,"source":"MODEL","type":"RUN_COMMAND","status":"DONE"}`,
		`{"step_index":2,"source":"MODEL","type":"CODE_ACTION","status":"ERROR"}`,
		`{"step_index":3,"source":"MODEL","type":"RUN_COMMAND","status":"RUNNING"}`,
		`{"step_index":4,"source":"MODEL","type":"VIEW_FILE","status":"PENDING"}`,
	}
	if got := stop(t, record, "Done.", nil); !strings.Contains(got, "1 of 2 steps failed") {
		t.Errorf("stop request = %q, want 1 of 2 steps failed", got)
	}
}

func TestStop_LiteralHome(t *testing.T) {
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "cli")
	t.Setenv("DEAR_RETRO", "")
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "team[1]"))
	for home, record := range map[string][]string{"team[1]": steps("a", 8, 2), "team1": steps("b", 1, 1)} {
		dir := filepath.Join(root, home, ".claude", "projects", "p")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "work.jsonl"), []byte(strings.Join(record, "\n")), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := stop(t, nil, "Done.", map[string]any{"transcript_path": "", "session_id": "work"})
	if !strings.Contains(got, "2 of 8 steps failed") {
		t.Errorf("request = %q, want only the current home's work", got)
	}
}

func TestFindConversationFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".claude", "projects", "p")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	session := filepath.Join(dir, "mine.jsonl")
	if err := os.WriteFile(session, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := findConversationFile("mine"); got != session {
		t.Errorf("findConversationFile(mine) = %q, want %q", got, session)
	}
	// Never another session's record.
	for _, sessionID := range []string{"", "someone-elses", "*", "m?ne", "../p/mine", `p\mine`} {
		if got := findConversationFile(sessionID); got != "" {
			t.Errorf("findConversationFile(%q) = %q, want empty", sessionID, got)
		}
	}
}
