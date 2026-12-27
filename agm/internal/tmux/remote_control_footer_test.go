package tmux

import (
	"strings"
	"testing"
)

func TestClaudeRemoteControlFooter(t *testing.T) {
	// A synthetic authenticated pane. No live session identifier or config.
	composer := "────────\n❯ \n────────\n  tester@host:/work\n  ⏸ plan mode on (shift+tab to cycle) · ← for agents\n"
	link := func(target, label string) string {
		return "\x1b]8;id=abc;" + target + "\x1b\\" + label + "\x1b]8;;\x1b\\"
	}
	const session = "https://claude.ai/code/session_abc123?from=cli"
	rc := link(session, "/rc")
	for _, tc := range []struct {
		name  string
		row   string
		ready bool
	}{
		{"standalone session link", strings.Repeat(" ", 75) + rc, true},
		{"unstyled label", "/rc", false},
		{"unrelated domain", link("https://example.org/code/session_abc", "/rc"), false},
		{"different destination", link("https://claude.ai/settings", "/rc"), false},
		{"ordinary output link", link(session, "running tests"), false},
		{"paired links", rc + rc, false},
		{"embedded in output", "see " + rc, false},
		{"active turn", rc + "\n ✻ Thinking… (esc to interrupt)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasTailOwnedClaudeComposer(composer + tc.row + "\n"); got != tc.ready {
				t.Errorf("composer readiness = %v, want %v", got, tc.ready)
			}
		})
	}
}
