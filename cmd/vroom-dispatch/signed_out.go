package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// agmTmuxSocket is the tmux server that agm keeps its sessions on. It mirrors
// tmux.GetSocketPath, which is internal to agm/. Without it tmux asks its
// default server, where a supervisor's pane is never found.
func agmTmuxSocket() string {
	if socket := os.Getenv("AGM_TMUX_SOCKET"); socket != "" {
		return socket
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "/tmp/agm.sock"
	}
	return filepath.Join(home, ".agm", "agm.sock")
}

// claudeSignedOutTurns are the lines, in lower case, that Claude Code ends a
// turn with when it has no working sign-in. A refused token adds a reason.
var claudeSignedOutTurns = []string{
	"please run /login · api error: 401",
	"not logged in · please run /login",
	"login expired · please run /login",
	"oauth token revoked · please run /login",
}

// claudeComposer returns the index of Claude Code's composer, the input line
// between two borders, or -1. A draft can take up more lines before the lower
// border. Prompts further up are history.
func claudeComposer(lines []string) int {
	for i, line := range slices.Backward(lines) {
		if line != "❯" && !strings.HasPrefix(line, "❯ ") {
			continue
		}
		below := slices.IndexFunc(lines[i+1:], isPaneBorder)
		if below == 0 || below > 0 && i > 0 && isPaneBorder(lines[i-1]) {
			return i
		}
	}
	return -1
}

func isPaneBorder(line string) bool { return strings.Trim(line, "─━┄┈╌╍ ") == "" }

// claudeLastTurnSignedOut reports whether the latest entry of the transcript is
// a turn that ended for want of a sign-in. Anything newer, such as a login or a
// running turn, means that the error is history.
func claudeLastTurnSignedOut(transcript []string) bool {
	var wrapped string // what a narrow pane moved below the entry's first line
	for _, line := range slices.Backward(transcript) {
		first, size := utf8.DecodeRuneInString(line)
		switch {
		case isPaneBorder(line), line == "not logged in · run /login":
			continue // the composer's border, and a status that stays up between turns
		case first < utf8.RuneSelf, strings.HasPrefix(line, "· api error"), strings.HasPrefix(line, "· please run"):
			wrapped = line + wrapped // each entry starts with a symbol, so this is the rest of one
			continue
		}
		// Only the symbol goes: a reply that opens with the error in quotes is a
		// supervisor talking about someone else's sign-in.
		entry := withoutSpaces(line[size:] + wrapped)
		return slices.ContainsFunc(claudeSignedOutTurns, func(turn string) bool {
			return strings.HasPrefix(entry, withoutSpaces(turn))
		})
	}
	return false
}

// withoutSpaces makes text comparable wherever a pane happened to wrap it.
func withoutSpaces(text string) string { return strings.Join(strings.Fields(text), "") }
