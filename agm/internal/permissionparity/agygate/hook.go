package agygate

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
)

// HookProtocol is the argument AGY's user-level PreToolUse hook passes to the
// agm binary. main intercepts it before Cobra, configuration or telemetry
// start, because it runs on every tool call.
const HookProtocol = "__agy-permission-gate"

// maxHookInputBytes bounds one hook payload so a huge tool input cannot
// exhaust memory in a process that runs on every call.
const maxHookInputBytes = 4 << 20

// hook exit codes follow the PreToolUse contract the repository's AGY hooks
// already use: 0 lets the call proceed, 2 blocks it.
const (
	exitProceed = 0
	exitBlock   = 2
)

type hookInput struct {
	ToolName  string         `json:"tool_name"`
	ToolInput map[string]any `json:"tool_input"`
}

// RunHook is the PreToolUse entry point. It returns the process exit code.
//
// Outside an AGM session (no AGM_SESSION_NAME) it does nothing, so the user's
// own AGY use is untouched. Inside one it fails closed: a missing or
// unreadable policy, or a payload it cannot parse, blocks the call.
func RunHook(stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	sessionName := getenv("AGM_SESSION_NAME")
	if sessionName == "" {
		return exitProceed
	}
	root := getenv("AGM_AGY_GATE_ROOT")
	if root == "" {
		home := getenv("HOME")
		if home == "" {
			return block(stdout, stderr, "cannot locate the AGM permission policy (HOME is unset)")
		}
		root = filepath.Join(home, ".agm", "agy")
	}
	policy, err := LoadPolicy(root, sessionName)
	if err != nil {
		if errors.Is(err, ErrPolicyMissing) {
			return block(stdout, stderr, "AGM wrote no permission policy for this session; relaunch it with agm")
		}
		return block(stdout, stderr, err.Error())
	}
	if !policy.Gated {
		return exitProceed
	}
	data, err := io.ReadAll(io.LimitReader(stdin, maxHookInputBytes+1))
	if err != nil {
		return block(stdout, stderr, "cannot read the tool call")
	}
	if len(data) > maxHookInputBytes {
		return block(stdout, stderr, "tool call is too large for the AGM permission gate")
	}
	var input hookInput
	if err := json.Unmarshal(data, &input); err != nil || input.ToolName == "" {
		return block(stdout, stderr, "cannot parse the tool call")
	}
	decision := Decide(policy, input.ToolName, input.ToolInput)
	if decision.Allow {
		return exitProceed
	}
	return block(stdout, stderr, fmt.Sprintf("%s %s", input.ToolName, decision.Reason))
}

func block(stdout, stderr io.Writer, reason string) int {
	message := "BLOCKED by the AGM permission gate: " + reason + ".\n\n" +
		"This unattended AGY session only runs tools its AGM role allows.\n" +
		"If you need this, escalate instead of working around it:\n" +
		"  agm escalate ask --kind blocked-action --context \"<why>\" \"<what you need>\""
	payload, err := json.Marshal(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":            "PreToolUse",
			"permissionDecision":       "deny",
			"permissionDecisionReason": message,
		},
		"permissionDecision": "deny",
		"denialReason":       message,
	})
	if err == nil {
		_, _ = fmt.Fprintln(stdout, string(payload))
	}
	_, _ = fmt.Fprintln(stderr, message)
	return exitBlock
}
