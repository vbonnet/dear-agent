package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Screens captured from Claude Code 2.1.358 without a sign-in. The composer stays
// in view, with a no-break space after its prompt sign.
const (
	composerView = "\n────────────────────────────────────────\n❯\u00a0Once fixed, send a message\n────────────────────────────────────────\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	// A token that stopped working, as a session keeps it from its launch.
	claudeTokenRefused = "❯ tick\n\n∷ Please run /login · API Error: 401 Invalid authentication credentials\n" + composerView
	// No sign-in at all.
	claudeNotLoggedIn = "❯ tick\n  ⎿  Not logged in · Please run /login\n\n" +
		"                                              Not logged in · run /login" + composerView
)

// agm keeps its sessions on a tmux server of its own, so tmux's default server
// has no supervisors to show.
func TestSignedOutSupervisorIsFoundOnAGMsTmuxServer(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	home, err := os.MkdirTemp("/tmp", "vroom-") //nolint:usetesting // t.TempDir paths exceed the tmux socket limit on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", home) // keeps the developer's own server out of this test
	t.Setenv("AGM_TMUX_SOCKET", "")

	socket := filepath.Join(home, ".agm", "agm.sock")
	screen := filepath.Join(home, "screen")
	if err := os.Mkdir(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(screen, []byte(claudeTokenRefused), 0o600); err != nil {
		t.Fatal(err)
	}
	sup := supervisor{Name: "vroom-orchestrator", Harness: "claude-code"}
	tmux := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("tmux", append([]string{"-u", "-S", socket}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	tmux("new-session", "-d", "-s", sup.Name, "-x", "100", "-y", "30", "cat "+screen+"; sleep 60")
	t.Cleanup(func() { tmux("kill-server") })
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(tmux("capture-pane", "-p", "-t", sup.Name), "auto mode on"); {
		if time.Now().After(deadline) {
			t.Fatal("the pane never showed the screen")
		}
		time.Sleep(20 * time.Millisecond)
	}

	if !isSupervisorAuthFailed(sup) {
		t.Error("a signed-out supervisor on agm's tmux server was not noticed")
	}
}

func TestClaudeSignedOutBehindItsComposer(t *testing.T) {
	for _, tt := range []struct {
		name, pane string
		want       bool
	}{
		{"token refused", claudeTokenRefused, true},
		{"not logged in", claudeNotLoggedIn, true},
		{"token refused, wrapped in a narrow pane",
			"❯ tick\n∷ Please run /login · API Error: 401 Invalid\nauthentication credentials" + composerView, true},
		{"token refused, wrapped inside the message",
			"❯ tick\n∷ Please run /login · API\nError: 401 Invalid\nauthentication credentials" + composerView, true},
		{"token refused, wrapped before the separator",
			"❯ tick\n∷ Please run /login\n· API Error: 401 Invalid authentication\ncredentials" + composerView, true},
		{"not logged in, wrapped before the separator",
			"❯ tick\n  ⎿  Not logged in\n     · Please run /login" + composerView, true},
		{"token refused, custom status lines below the composer",
			"∷ Please run /login · API Error: 401 Invalid authentication credentials\n────\n❯\n────\n" +
				"  user@host:/private/tmp/wd\n  ⏸ plan mode on (shift+tab to cycle)\n  ● high · /effort", true},
		{"healthy with custom status lines, after work on a sign-in bug",
			"⏺ Claude returned 401 Unauthorized until /login was run. Fixed.\n────\n❯\n────\n" +
				"  user@host:/private/tmp/wd\n  ⏸ plan mode on (shift+tab to cycle)\n  ● high · /effort", false},
		{"token refused, with a draft of several lines in the composer",
			"❯ tick\n∷ Please run /login · API Error: 401 Invalid authentication credentials\n────\n❯\u00a0Once fixed,\n  send a message\n\n  to the worker\n────\n  ⏵⏵ auto mode on", true},
		{"next turn worked, with a draft of several lines in the composer",
			"∷ Please run /login · API Error: 401 Invalid authentication credentials\n❯ tick\n⏺ Nothing to do.\n────\n❯\u00a0Once fixed,\n  send a message\n────\n  ⏵⏵ auto mode on", false},
		{"signed in again",
			"∷ Please run /login · API Error: 401 Invalid authentication credentials\n❯ /login\n  ⎿  Login successful" + composerView, false},
		{"next turn worked",
			"∷ Please run /login · API Error: 401 Invalid authentication credentials\n❯ tick\n⏺ Nothing to do." + composerView, false},
		{"next turn is running",
			"∷ Please run /login · API Error: 401 Invalid authentication credentials\n❯ tick\n✻ Working… (3s · esc to interrupt)" + composerView, false},
		{"idle with only the status line",
			"⏺ Nothing to do.\n                 Not logged in · run /login" + composerView, false},
		{"supervisor quotes the error",
			"⏺ The worker stopped at \"Please run /login · API Error: 401\", so I escalated it." + composerView, false},
		{"supervisor opens its reply with the quoted error",
			"⏺ \"Please run /login · API Error: 401\" is what the worker stopped at, so I escalated it." + composerView, false},
		{"supervisor opens its reply with the error as code",
			"⏺ `Please run /login · API Error: 401 Invalid`\nis what the worker shows." + composerView, false},
		{"login menu open",
			"  ⎿  Not logged in · Please run /login\n▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔▔\n  Login\n\n  Select login method:\n\n" +
				"  ❯ 1. Claude account with subscription\n    2. Anthropic Console account\n\n  esc to cancel", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := supervisorPaneAuthFailed(tt.pane, "claude-code"); got != tt.want {
				t.Errorf("signed out = %t, want %t", got, tt.want)
			}
		})
	}
}
