package tmux

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// Sessions created before durable AGM bindings existed carry a pane PID and
// server session ID but no stable binding. Strict exact-target delivery must
// still reach them when the caller did not request a stable binding; callers
// that do request one are rejected earlier by validateReadyDeliveryTarget.
func TestExactTargetDeliveryAcceptsLegacySessionWithoutStableBinding(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping isolated tmux legacy-binding integration in short mode")
	}
	skipIfNoTmux(t)
	socketPath, cleanup := setupTestSocket(t)
	defer cleanup()

	output, err := exec.Command("tmux", "-S", socketPath, "new-session", "-d", "-P",
		"-F", "#{pane_id}|#{pane_pid}|#{session_id}", "-s", "exact-legacy").CombinedOutput()
	if err != nil {
		t.Fatalf("create legacy session: %v: %s", err, output)
	}
	fields := strings.Split(strings.TrimSpace(string(output)), "|")
	if len(fields) != 3 {
		t.Fatalf("legacy session identity = %q", output)
	}
	panePID, err := strconv.Atoi(fields[1])
	if err != nil || panePID <= 0 {
		t.Fatalf("legacy pane PID = %q", fields[1])
	}
	target := exactPasteTarget{PaneID: fields[0], PanePID: panePID, SessionID: fields[2]}
	if !target.strict() {
		t.Fatal("legacy target with pane PID and session ID must use strict delivery")
	}
	if err := target.validate(); err != nil {
		t.Fatalf("validate() for an unbound legacy session = %v, want nil", err)
	}

	const text = "LEGACY_SESSION_STILL_RECEIVES_INPUT"
	bufferName := "agm-cmd-legacy"
	loadTmuxBufferForTest(t, socketPath, bufferName, text)
	if err := pasteBufferToExactTarget(t.Context(), socketPath, bufferName, target, "codex-cli", false); err != nil {
		t.Fatalf("paste into unbound legacy session: %v", err)
	}
	if capture := captureExactDeliveryPane(t, socketPath, target.PaneID); !strings.Contains(capture, text) {
		t.Fatalf("legacy pane capture = %q, want pasted text", capture)
	}

	bound := target
	bound.StableSessionID = "stable-session"
	if err := bound.validate(); err != nil {
		t.Fatalf("validate() with a well-formed binding = %v", err)
	}
	loadTmuxBufferForTest(t, socketPath, "agm-cmd-legacy-bound", "MUST_NOT_PASTE")
	if err := pasteBufferToExactTarget(t.Context(), socketPath, "agm-cmd-legacy-bound", bound, "codex-cli", false); err == nil || PromptSubmissionMayHaveOccurred(err) {
		t.Fatalf("paste expecting a binding the session lacks = %v, want definite refusal", err)
	}
}
