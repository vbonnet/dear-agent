// Package state provides state functionality.
package state

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/tmux"
)

// State represents Claude Code session states
type State string

const (
	// StateReady indicates Claude is idle, waiting for input
	StateReady State = "ready"

	// StateThinking indicates Claude is processing (spinner visible)
	StateThinking State = "thinking"

	// StateBlockedAuth indicates y/N authentication prompt
	StateBlockedAuth State = "blocked_auth"

	// StateBlockedInput indicates AskUserQuestion prompt
	StateBlockedInput State = "blocked_input"

	// StateBlockedPermission indicates a permission prompt (Do you want to proceed?)
	StateBlockedPermission State = "blocked_permission"

	// StateStuck indicates no token output for > threshold duration
	StateStuck State = "stuck"

	// StateWaitingAgent indicates waiting for a sub-agent or background task
	StateWaitingAgent State = "waiting_agent"

	// StateLooping indicates an orchestrator or monitoring loop
	StateLooping State = "looping"

	// StateBackgroundTasksView indicates the "Background Tasks" read-only overlay is open.
	// This overlay blocks message delivery but can be dismissed by sending Left/Escape.
	StateBackgroundTasksView State = "background_tasks_view"

	// StateUnknown indicates unable to determine state
	StateUnknown State = "unknown"
)

// DetectionResult contains state detection outcome
type DetectionResult struct {
	State      State     // Detected state
	Timestamp  time.Time // When detection occurred
	Evidence   string    // Text evidence for detection
	Confidence string    // high, medium, low
}

// Detector provides visual parsing of interactive harness session state.
type Detector struct {
	// Regex patterns for state detection
	thinkingPattern          *regexp.Regexp
	blockedAuthPattern       *regexp.Regexp
	blockedInputPattern      *regexp.Regexp
	blockedPermissionPattern *regexp.Regexp
	readyPattern             *regexp.Regexp
	agyReadyPattern          *regexp.Regexp
	agySurveyPattern         *regexp.Regexp
	waitingAgentPattern      *regexp.Regexp
	loopingPattern           *regexp.Regexp
	backgroundTasksPattern   *regexp.Regexp

	// Stuck detection threshold
	stuckThreshold time.Duration
}

// NewDetector creates a new state detector with default patterns
func NewDetector() *Detector {
	return &Detector{
		// Thinking: Spinner characters (⣾ ⣽ ⣻ ⢿ ⡿ ⣟ ⣯ ⣷)
		thinkingPattern: regexp.MustCompile(`[⣾⣽⣻⢿⡿⣟⣯⣷]`),

		// Blocked Auth: "y/N" or "Y/n" patterns (case insensitive)
		blockedAuthPattern: regexp.MustCompile(`(?i)\b([yY]/[nN]|[nN]/[yY])\b`),

		// Blocked Input: AskUserQuestion indicators
		// Must have BOTH a question keyword AND numbered/lettered options to avoid
		// false positives from Claude's output containing numbered lists.
		blockedInputPattern: regexp.MustCompile(
			`(?ms)` + // Multiline + dotall mode
				`(` +
				`(?:Choose|Select|Pick|Which).*[:?][\s\S]*?\b(?:1\.|2\.|3\.|A\.|B\.|C\.)\s+` + // Question keyword followed by options
				`|` +
				`\b(?:1\.|2\.|3\.|A\.|B\.|C\.)\s+[\s\S]*?(?:Choose|Select|Pick|Which).*[:?]` + // Options followed by question keyword
				`|` +
				`\[.*\].*\[.*\]` + // [Option 1] [Option 2] pattern (already specific enough)
				`)`,
		),

		// Blocked Permission: Claude Code permission prompt with ❯ selector
		// Pattern: "Do you want to proceed?" followed by "❯ 1. Yes" / "2. No"
		// This MUST be checked before the ready pattern because the ❯ in
		// "❯ 1. Yes" is a selector arrow, not the idle prompt.
		blockedPermissionPattern: regexp.MustCompile(
			`(?ms)` +
				`(` +
				`Do you want to proceed\?` + // Claude Code permission question
				`|` +
				`❯\s+\d+\.\s+(?:Yes|No|Allow|Deny|Approve|Reject)` + // ❯ selector on Yes/No option
				`|` +
				`AGM permission required` + // Pi managed extension confirmation
				`)`,
		),

		// Ready: Claude prompt (❯) at end of a line in the output.
		// Uses (?m) so $ matches end-of-line, not just end-of-text.
		// Includes \x{00a0} (NBSP) because Claude Code renders ❯ followed by NBSP.
		// The pane may have a status bar (━━━) and trailing blank lines after the prompt.
		readyPattern: regexp.MustCompile(`(?m)❯[\s\x{00a0}]*$`),

		// AGY Ready: the live AGY interactive prompt is a bare ">" line after
		// the last response. Keep it line-anchored so trust/menu lines like
		// "> Yes, I trust this folder" do not become sendable prompts.
		agyReadyPattern:  regexp.MustCompile(`(?m)^\s*>\s*$`),
		agySurveyPattern: regexp.MustCompile(`(?i)(?:How's the CLI experience so far\?|\[1\]\s*Good\s*\[2\]\s*Fine\s*\[3\]\s*Bad\s*\[0\]\s*Skip)`),

		// Waiting Agent: sub-agent or background task indicators
		// Matches "Agent:", "Launching agent", "agent to", spinner with agent context
		waitingAgentPattern: regexp.MustCompile(
			`(?mi)` +
				`(` +
				`\bAgent\b.*(?:running|launched|starting|working)` +
				`|` +
				`(?:Launching|Spawning|Starting)\s+(?:agent|sub-?agent)` +
				`|` +
				`\bagent\s+to\s+` + // "I'll use the agent to..."
				`|` +
				`run_in_background` +
				`)`,
		),

		// Looping: orchestrator or monitoring loop indicators
		loopingPattern: regexp.MustCompile(
			`(?mi)` +
				`(` +
				`/loop\s+` +
				`|` +
				`(?:iteration|interval|polling|monitoring)\s+\d+` +
				`|` +
				`(?:Checking|Polling|Monitoring)\s+(?:every|each)\s+` +
				`|` +
				`(?:Running|Executing)\s+(?:iteration|cycle)\b` +
				`)`,
		),

		// Background Tasks: Claude Code read-only overlay
		// Pattern: "Background tasks" heading AND navigation hint on same screen.
		// The overlay shows: "Background tasks / No tasks currently running /
		// ↑/↓ to select · Enter to view · ←/Esc to close"
		backgroundTasksPattern: regexp.MustCompile(
			`(?ms)Background tasks[\s\S]*?to select.*(?:Esc|←).*to close`,
		),

		// Stuck threshold: 60 seconds of no tokens
		stuckThreshold: 60 * time.Second,
	}
}

// DetectState analyzes pane output to determine current state.
//
// A pane often shows several markers at once, so the order decides. What holds
// the input focus comes first, then a waiting prompt, then a sign of work, then
// a question. Silence matters only when nothing on the pane says more.
func (d *Detector) DetectState(output string, lastOutputTime time.Time) DetectionResult {
	now := time.Now()
	plain := tmux.PlainPaneText(output)

	result, found := d.detectDialog(plain)
	if !found {
		result, found = d.detectPrompt(plain, output)
	}
	if !found {
		result, found = d.detectWork(plain)
	}
	if !found {
		result, found = d.detectQuestion(plain)
	}
	if !found {
		result = d.detectSilence(now.Sub(lastOutputTime))
	}
	result.Timestamp = now
	return result
}

// detectDialog finds what owns the input focus even when a prompt is still
// visible.
func (d *Detector) detectDialog(output string) (DetectionResult, bool) {
	switch {
	// Permission prompts show "Do you want to proceed?\n❯ 1. Yes\n  2. No". The
	// ❯ there is a menu selector, which the ready pattern would take for the
	// Claude prompt.
	case d.blockedPermissionPattern.MatchString(output):
		return d.matched(StateBlockedPermission, "high", output, d.blockedPermissionPattern, 80), true

	case d.backgroundTasksPattern.MatchString(output):
		return d.matched(StateBackgroundTasksView, "high", output, d.backgroundTasksPattern, 80), true

	// AGY's feedback footer owns input focus even when a bare ">" prompt is
	// still visible. Treat it as a dismissible overlay.
	case d.agySurveyOverlayActive(output):
		return d.matched(StateBackgroundTasksView, "high", output, d.agySurveyPattern, 80), true
	}
	return DetectionResult{}, false
}

// detectPrompt finds a prompt that waits for input. Managed Pi reports its own
// status, so that status also says when it's working. Styled is the output with
// its escape codes, which tell a Codex placeholder from a typed draft.
func (d *Detector) detectPrompt(output, styled string) (DetectionResult, bool) {
	ready := func(evidence string) (DetectionResult, bool) {
		return DetectionResult{State: StateReady, Evidence: evidence, Confidence: "high"}, true
	}
	switch latestPiManagedState(output) {
	case "ready":
		return ready("managed Pi ready status")
	case "working":
		return DetectionResult{State: StateThinking, Evidence: "managed Pi working status", Confidence: "high"}, true
	}
	switch {
	case d.readyPattern.MatchString(output):
		return ready("Claude prompt (❯) detected")
	case tmux.IsCodexComposerReady(styled):
		return ready("Codex composer detected")
	case d.agyReadyPattern.MatchString(output):
		return ready("AGY prompt detected")
	}
	return DetectionResult{}, false
}

// detectWork finds a spinner, and what it's for. The agent and loop markers
// count only beside a spinner, because finished output mentions "iteration",
// "monitoring", and agents too.
func (d *Detector) detectWork(output string) (DetectionResult, bool) {
	switch {
	case !d.thinkingPattern.MatchString(output):
		return DetectionResult{}, false
	case d.waitingAgentPattern.MatchString(output):
		return d.matched(StateWaitingAgent, "medium", output, d.waitingAgentPattern, 80), true
	case d.loopingPattern.MatchString(output):
		return d.matched(StateLooping, "medium", output, d.loopingPattern, 80), true
	}
	return d.matched(StateThinking, "high", output, d.thinkingPattern, 50), true
}

// detectQuestion finds a question that waits for an answer.
func (d *Detector) detectQuestion(output string) (DetectionResult, bool) {
	switch {
	case d.blockedAuthPattern.MatchString(output):
		return d.matched(StateBlockedAuth, "high", output, d.blockedAuthPattern, 100), true
	case d.blockedInputPattern.MatchString(output):
		return d.matched(StateBlockedInput, "high", output, d.blockedInputPattern, 150), true
	}
	return DetectionResult{}, false
}

func (d *Detector) detectSilence(silence time.Duration) DetectionResult {
	if silence > d.stuckThreshold {
		return DetectionResult{State: StateStuck, Evidence: fmt.Sprintf("No tokens for %v", silence), Confidence: "medium"}
	}
	return DetectionResult{State: StateUnknown, Evidence: "No recognizable pattern", Confidence: "low"}
}

// matched builds the result for a pattern, with the text around it as evidence.
func (d *Detector) matched(state State, confidence, output string, pattern *regexp.Regexp, contextChars int) DetectionResult {
	return DetectionResult{
		State:      state,
		Evidence:   d.extractEvidence(output, pattern, contextChars),
		Confidence: confidence,
	}
}

// extractEvidence extracts context around matched pattern
func (d *Detector) extractEvidence(output string, pattern *regexp.Regexp, contextChars int) string {
	match := pattern.FindStringIndex(output)
	if match == nil {
		return ""
	}

	start := match[0] - contextChars
	if start < 0 {
		start = 0
	}

	end := match[1] + contextChars
	if end > len(output) {
		end = len(output)
	}

	evidence := output[start:end]

	// Truncate to single line if multiline
	lines := strings.Split(evidence, "\n")
	if len(lines) > 3 {
		evidence = strings.Join(lines[:3], "\n") + "..."
	}

	return strings.TrimSpace(evidence)
}

// SetStuckThreshold allows customizing stuck detection duration
func (d *Detector) SetStuckThreshold(duration time.Duration) {
	d.stuckThreshold = duration
}

// String returns human-readable state name
func (s State) String() string {
	return string(s)
}

// IsBlocked returns true if state requires user intervention
func (s State) IsBlocked() bool {
	return s == StateBlockedAuth || s == StateBlockedInput || s == StateBlockedPermission
}

// IsOverlay returns true if state is a dismissible UI overlay that can be auto-recovered
func (s State) IsOverlay() bool {
	return s == StateBackgroundTasksView
}

// IsActive returns true if Claude is actively processing
func (s State) IsActive() bool {
	return s == StateThinking || s == StateWaitingAgent || s == StateLooping
}

// IsIdle returns true if Claude is waiting for input
func (s State) IsIdle() bool {
	return s == StateReady
}

// IsWaiting returns true if session is waiting for external response
func (s State) IsWaiting() bool {
	return s == StateWaitingAgent
}

// CheckCanReceive determines if the session can accept input based on pane content.
// This is orthogonal to display state — it only cares about whether typing into
// the tmux pane right now would be received by Claude as a new prompt.
//
// Returns:
//   - CanReceiveYes:   prompt (❯) visible at end, no permission dialog → send directly
//   - CanReceiveNo:    permission dialog active → cannot send, needs human intervention
//   - CanReceiveQueue: no prompt visible (busy/working) → queue for later delivery
//
// Note: Alive status (Stopped/Archived/NotFound) is checked at the session level.
func (d *Detector) CheckCanReceive(output string) CanReceive {
	styledOutput := output
	output = tmux.PlainPaneText(output)

	// Permission dialog blocks input — ❯ appears as selector, not prompt
	if d.blockedPermissionPattern.MatchString(output) {
		return CanReceiveNo
	}

	// Background Tasks overlay blocks input but is auto-dismissible
	if d.backgroundTasksPattern.MatchString(output) {
		return CanReceiveOverlay
	}
	if d.agySurveyOverlayActive(output) {
		return CanReceiveOverlay
	}
	if piState := latestPiManagedState(output); piState != "" {
		if piState == "ready" {
			return CanReceiveYes
		}
		return CanReceiveQueue
	}

	// Prompt chevron at end of output = session is at idle prompt, can receive
	if d.readyPattern.MatchString(output) {
		return CanReceiveYes
	}

	// Complete Codex composer visible = session is at idle prompt, can receive.
	if tmux.IsCodexComposerReady(styledOutput) {
		return CanReceiveYes
	}

	// AGY bare prompt visible = session is at idle prompt, can receive.
	if d.agyReadyPattern.MatchString(output) {
		return CanReceiveYes
	}

	// No prompt visible = session is busy, queue for later
	return CanReceiveQueue
}

func latestPiManagedState(output string) string {
	index := strings.LastIndex(output, "AGM ")
	if index < 0 {
		return ""
	}
	fields := strings.Fields(output[index:])
	if len(fields) < 2 {
		return ""
	}
	parts := strings.SplitN(fields[1], "/", 2)
	if len(parts) != 2 {
		return ""
	}
	if parts[0] != "plan" && parts[0] != "default" && parts[0] != "auto" {
		return ""
	}
	if parts[1] != "ready" && parts[1] != "working" {
		return ""
	}
	return parts[1]
}

// agySurveyOverlayActive distinguishes a live survey from stale survey text
// retained in scrollback. A bare AGY composer after the final survey marker is
// current and sendable; a prompt before the marker still belongs to history.
func (d *Detector) agySurveyOverlayActive(output string) bool {
	matches := d.agySurveyPattern.FindAllStringIndex(output, -1)
	if len(matches) == 0 {
		return false
	}
	lastSurveyEnd := matches[len(matches)-1][1]
	return !d.agyReadyPattern.MatchString(output[lastSurveyEnd:])
}

// CanReceive represents whether a session can accept input right now.
type CanReceive string

// CanReceive values describing whether a session can accept input.
const (
	CanReceiveYes      CanReceive = "YES"       // Prompt visible, send directly
	CanReceiveNo       CanReceive = "NO"        // Permission dialog, needs human
	CanReceiveQueue    CanReceive = "QUEUE"     // Busy, queue for later
	CanReceiveOverlay  CanReceive = "OVERLAY"   // Dismissible overlay active, auto-recoverable
	CanReceiveNotFound CanReceive = "NOT_FOUND" // Tmux session does not exist
)
