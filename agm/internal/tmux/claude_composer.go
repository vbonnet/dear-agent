package tmux

import (
	"regexp"
	"strings"
)

func hasTailOwnedClaudeComposer(content string) bool {
	lines := strings.Split(content, "\n")
	promptIndex := -1
	for i, line := range lines {
		plainLine := strings.TrimSpace(stripANSI(line))
		if plainLine == "❯" || strings.HasPrefix(plainLine, "❯") && HasGhostTextInANSI(line) {
			promptIndex = i
		}
	}
	if promptIndex < 0 {
		return false
	}
	// The composer owns the tail only when every line below the ❯ input line is
	// the composer box's border or its idle status footer — never active
	// output. Any unrecognised/dynamic line (a spinner, tool progress like
	// "Running tests") fails closed, which is what keeps a mid-turn ❯ from being
	// read as ready.
	for _, line := range lines[promptIndex+1:] {
		if !isClaudeComposerFooterChrome(line) {
			return false
		}
	}
	return true
}

// claudeStatusCwdPattern matches the status-footer cwd anchor "user@host:/path".
var claudeStatusCwdPattern = regexp.MustCompile(`^\S+@\S+:`)

// An authenticated Claude session adds a standalone remote-control link.
// Reject ordinary hyperlinks, bare /rc output and links embedded in progress.
var claudeRemoteControlLink = regexp.MustCompile(
	`^\x1b\]8;(?:id=[A-Za-z0-9_-]+)?;https://claude\.ai/code/session_[A-Za-z0-9_-]+(?:\?from=cli)?(?:\x1b\\|\a)/rc\x1b\]8;;(?:\x1b\\|\a)$`)

// Remove only color and text styling. Cursor movement or unrelated terminal
// commands are not evidence of an idle session.
var claudeFooterStyle = regexp.MustCompile(`\x1b\[[0-9:;]*m`)

// isClaudeComposerFooterChrome reports whether a line rendered below the ❯ input
// line is part of the composer's idle box/status footer rather than active
// output. Claude Code's status footer (cwd@host, mode, auth, effort, hints)
// grew several lines across releases; recognise those variants so a ready
// composer is not mistaken for a running turn (ce-wn4qe), while a spinner or any
// dynamic tool output below the composer still fails closed.
func isClaudeComposerFooterChrome(line string) bool {
	if strings.Contains(line, "\x1b]8;") {
		unstyled := claudeFooterStyle.ReplaceAllString(line, "")
		if claudeRemoteControlLink.MatchString(strings.TrimSpace(unstyled)) {
			return true
		}
	}
	plain := strings.TrimSpace(stripANSI(line))
	if plain == "" {
		return true
	}
	// Box borders / decorative rules.
	if strings.Trim(plain, "─━┄┈╌╍═│┃┆┊╎╏┌┐└┘├┤┬┴┼╭╮╰╯ ") == "" {
		return true
	}
	lower := strings.ToLower(plain)
	// A running turn is never idle chrome.
	if strings.Contains(lower, "esc to interrupt") || hasActiveSpinner(plain) {
		return false
	}
	// Known status-footer / hint tokens across Claude Code releases. These are
	// deliberately specific (mode lines use their "… on" form, auth uses the full
	// "not logged in" / "run /login") so ordinary model output that merely
	// contains a word like "/model" is not mistaken for footer chrome.
	for _, marker := range []string{
		"? for shortcuts", "for shortcuts", "shift+tab", "← for agents",
		"bypass permissions on", "accept edits on", "plan mode on", "auto-accept edits",
		"run /login", "not logged in",
		"· /effort", "context left", "% context",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	// Status-line cwd anchor, e.g. "vbonnet@mac:/private/tmp/wd".
	return claudeStatusCwdPattern.MatchString(plain)
}
