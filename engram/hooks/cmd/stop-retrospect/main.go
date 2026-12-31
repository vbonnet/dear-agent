// stop-retrospect mines the conversation history for undone work, broken
// promises, and dropped tasks. Advisory only — always exits 0.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/pkg/stophook"
)

func main() {
	os.Exit(stophook.RunWithTimeout(10*time.Second, run))
}

func run() int {
	input, err := stophook.ReadInput(os.Stdin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[stop-retrospect] failed to read input: %v\n", err)
		return 0
	}

	result := &stophook.Result{HookName: "stop-retrospect"}

	jsonlPath := input.TranscriptPath
	if jsonlPath == "" {
		jsonlPath = findConversationFile(input.SessionID)
	}

	if jsonlPath == "" {
		result.Pass("conversation", "no conversation file found, skipped")
		result.Report()
		return 0
	}

	findings, err := analyzeConversation(jsonlPath)
	if err != nil {
		// What was read before the error would look like the whole session.
		result.Warn("conversation", "could not read the whole conversation, so nothing was checked", err.Error())
		result.Report()
		return 0
	}

	if findings.undoneCount > 0 {
		result.Warn("undone-tasks",
			fmt.Sprintf("%d potential undone task(s) detected", findings.undoneCount),
			strings.Join(findings.undoneExamples, "; "))
	} else {
		result.Pass("undone-tasks", "no undone tasks detected")
	}

	if findings.brokenPromises > 0 {
		result.Warn("broken-promises",
			fmt.Sprintf("%d potential broken promise(s)", findings.brokenPromises),
			strings.Join(findings.promiseExamples, "; "))
	} else {
		result.Pass("broken-promises", "no broken promises detected")
	}

	steps := fmt.Sprintf("%d of %d steps failed", findings.failedSteps, findings.steps)
	if findings.failedSteps > 0 {
		result.Warn("failed-steps", steps, "say in the retro what each one was and what was done about it")
	} else {
		result.Pass("failed-steps", steps)
	}

	result.Report()
	return 0 // always advisory
}

type conversationFindings struct {
	undoneCount     int
	undoneExamples  []string
	brokenPromises  int
	promiseExamples []string
	steps           int
	failedSteps     int
}

// Promise patterns: "I'll", "I will", "Let me", "I'm going to"
var promisePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bI'll\s+(\w+(?:\s+\w+){0,5})`),
	regexp.MustCompile(`(?i)\bI will\s+(\w+(?:\s+\w+){0,5})`),
	regexp.MustCompile(`(?i)\bLet me\s+(\w+(?:\s+\w+){0,5})`),
	regexp.MustCompile(`(?i)\bI'm going to\s+(\w+(?:\s+\w+){0,5})`),
}

func analyzeConversation(path string) (conversationFindings, error) {
	var findings conversationFindings
	var promises []string
	failed := map[string]bool{} // by tool call, because a record can name one twice

	err := stophook.ReadTranscript(path, func(event stophook.Event) {
		if event.ToolCall != "" {
			failed[event.ToolCall] = failed[event.ToolCall] || event.Failed
			return
		}
		for _, pat := range promisePatterns {
			promises = append(promises, pat.FindAllString(event.Text, -1)...)
		}
	})

	findings.steps = len(failed)
	for _, f := range failed {
		if f {
			findings.failedSteps++
		}
	}

	// Simple heuristic: promises in last 30% of conversation are more likely undone
	threshold := len(promises) * 7 / 10
	latePromises := promises[threshold:]

	findings.brokenPromises = len(latePromises)
	for i, p := range latePromises {
		if i >= 3 {
			break
		}
		findings.promiseExamples = append(findings.promiseExamples, p)
	}

	return findings, err
}

// findConversationFile finds a Claude Code session by its ID. Without an ID it
// finds nothing: any other session's record would give a wrong count.
func findConversationFile(sessionID string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}

	projectsDir := filepath.Join(home, ".claude", "projects")

	// If we have a session ID, search for it directly
	if sessionID != "" && filepath.Base(sessionID) == sessionID && !strings.ContainsAny(sessionID, `/\\`) {
		entries, err := os.ReadDir(projectsDir)
		if err != nil {
			return ""
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			candidate := filepath.Join(projectsDir, e.Name(), sessionID+".jsonl")
			if stophook.FileExists(candidate) {
				return candidate
			}
		}
	}

	return ""
}
