package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func analyze(t *testing.T, lines ...string) conversationFindings {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	findings, err := analyzeConversation(path)
	if err != nil {
		t.Fatal(err)
	}
	return findings
}

func TestAnalyzeConversation_Empty(t *testing.T) {
	findings := analyze(t)
	if findings.brokenPromises != 0 || findings.steps != 0 || findings.failedSteps != 0 {
		t.Errorf("expected nothing in an empty session, got %+v", findings)
	}
}

func TestAnalyzeConversation_WithPromises(t *testing.T) {
	findings := analyze(t,
		`{"type":"assistant","message":{"role":"assistant","content":"I'll fix the bug"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":"Let me update the docs"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":"I will add tests"}}`,
	)
	// Late promises (last 30%) should be detected
	if findings.brokenPromises == 0 {
		t.Error("expected some broken promises from late conversation")
	}
}

// A long session has most of its failures past the first few hundred lines, and
// one result can be larger than any fixed line limit.
func TestAnalyzeConversation_CountsTheWholeSession(t *testing.T) {
	result := func(id int, failed bool, content string) string {
		return fmt.Sprintf(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t%d","is_error":%t,"content":%q}]}}`,
			id, failed, content)
	}
	var lines []string
	for id := range 1200 {
		lines = append(lines, result(id, id%100 == 99, "x"))
	}
	lines = append(lines, result(1200, false, strings.Repeat("x", 3<<20)), result(1201, true, "x"), result(1201, true, "x"))

	findings := analyze(t, lines...)
	if findings.steps != 1202 || findings.failedSteps != 13 {
		t.Errorf("got %d of %d steps failed, want 13 of 1202", findings.failedSteps, findings.steps)
	}
}

func TestAnalyzeConversation_OnlyCountsFinishedSteps(t *testing.T) {
	findings := analyze(t,
		`{"step_index":1,"source":"MODEL","type":"RUN_COMMAND","status":"DONE"}`,
		`{"step_index":2,"source":"MODEL","type":"CODE_ACTION","status":"ERROR"}`,
		`{"step_index":3,"source":"MODEL","type":"RUN_COMMAND","status":"RUNNING"}`,
		`{"step_index":4,"source":"MODEL","type":"VIEW_FILE","status":"PENDING"}`,
	)
	if findings.steps != 2 || findings.failedSteps != 1 {
		t.Errorf("got %d of %d steps failed, want 1 of 2", findings.failedSteps, findings.steps)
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
	for _, sessionID := range []string{"", "someone-elses"} {
		if got := findConversationFile(sessionID); got != "" {
			t.Errorf("findConversationFile(%q) = %q, want empty", sessionID, got)
		}
	}
}

func TestFindConversationFile_RejectsPathShapedSessionID(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	for _, sessionID := range []string{"../outside", "nested/session", `nested\\session`} {
		if got := findConversationFile(sessionID); got != "" {
			t.Errorf("findConversationFile(%q) = %q, want empty", sessionID, got)
		}
	}
}
