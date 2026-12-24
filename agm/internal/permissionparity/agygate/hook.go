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

// AGY's PreToolUse decisions. "allow" adds no restriction: AGY's own
// permission layer still applies where it is active.
const (
	decisionAllow = "allow"
	decisionDeny  = "deny"
)

type hookInput struct {
	ToolCall struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"toolCall"`
}

type hookOutput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

// RunHook is the PreToolUse entry point. It always prints one decision and
// returns the process exit code, which is 0 for a deny too: AGY ignores a user
// hook that exits non-zero and runs the tool, so an exit code can never block
// a call. It always prints a decision because AGY builds have denied headless
// calls when a hook printed none.
//
// Outside an AGM session (no AGM_SESSION_NAME) it answers "allow", so the
// user's own AGY permissions decide. Inside one it fails closed: a missing or
// unreadable policy, a payload it cannot parse, or a panic denies the call.
func RunHook(stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) (code int) {
	defer func() {
		if recovered := recover(); recovered != nil {
			code = deny(stdout, stderr, fmt.Sprintf("the gate crashed: %v", recovered))
		}
	}()
	sessionName := getenv("AGM_SESSION_NAME")
	if sessionName == "" {
		return allow(stdout, stderr)
	}
	root := getenv("AGM_AGY_GATE_ROOT")
	if root == "" {
		home := getenv("HOME")
		if home == "" {
			return deny(stdout, stderr, "cannot locate the AGM permission policy (HOME is unset)")
		}
		root = filepath.Join(home, ".agm", "agy")
	}
	policy, err := LoadPolicy(root, sessionName)
	if err != nil {
		if errors.Is(err, ErrPolicyMissing) {
			return deny(stdout, stderr, "AGM wrote no permission policy for this session; relaunch it with agm")
		}
		return deny(stdout, stderr, err.Error())
	}
	if !policy.Gated {
		return allow(stdout, stderr)
	}
	data, err := io.ReadAll(io.LimitReader(stdin, maxHookInputBytes+1))
	if err != nil {
		return deny(stdout, stderr, "cannot read the tool call")
	}
	if len(data) > maxHookInputBytes {
		return deny(stdout, stderr, "tool call is too large for the AGM permission gate")
	}
	var input hookInput
	if err := json.Unmarshal(data, &input); err != nil || input.ToolCall.Name == "" {
		return deny(stdout, stderr, "cannot parse the tool call")
	}
	decision := Decide(policy, input.ToolCall.Name, input.ToolCall.Args)
	if decision.Allow {
		return allow(stdout, stderr)
	}
	return deny(stdout, stderr, fmt.Sprintf("%s %s", input.ToolCall.Name, decision.Reason))
}

func allow(stdout, stderr io.Writer) int {
	return emit(stdout, stderr, hookOutput{Decision: decisionAllow})
}

func deny(stdout, stderr io.Writer, reason string) int {
	message := "BLOCKED by the AGM permission gate: " + reason + ".\n\n" +
		"This unattended AGY session only runs tools its AGM role allows.\n" +
		"If you need this, escalate instead of working around it:\n" +
		"  agm escalate ask --kind blocked-action --context \"<why>\" \"<what you need>\""
	_, _ = fmt.Fprintln(stderr, message)
	return emit(stdout, stderr, hookOutput{Decision: decisionDeny, Reason: message})
}

// emit writes the decision. A decision that cannot be written cannot be
// enforced either, so that is the one case reported through the exit code.
func emit(stdout, stderr io.Writer, output hookOutput) int {
	if err := json.NewEncoder(stdout).Encode(output); err != nil {
		_, _ = fmt.Fprintf(stderr, "agm permission gate could not write its decision: %v\n", err)
		return 1
	}
	return 0
}
