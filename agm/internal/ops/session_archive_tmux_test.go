package ops

import (
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

// tmuxServers starts AGM's tmux server and a separate default server, the one
// plain `tmux` talks to, both private to the test.
func tmuxServers(t *testing.T) (agm, personal func(args ...string) string) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	dir := t.TempDir()
	socket := filepath.Join(dir, "agm.sock")
	t.Setenv("AGM_TMUX_SOCKET", socket)
	t.Setenv("TMUX_TMPDIR", dir)
	t.Setenv("TMUX", "")
	run := func(server ...string) func(args ...string) string {
		return func(args ...string) string {
			out, _ := exec.Command("tmux", append(slices.Clone(server), args...)...).CombinedOutput()
			return strings.TrimSpace(string(out))
		}
	}
	agm, personal = run("-S", socket), run()
	t.Cleanup(func() { agm("kill-server"); personal("kill-server") })
	return agm, personal
}

func startSession(t *testing.T, server func(...string) string, name string) {
	t.Helper()
	if out := server("new-session", "-d", "-s", name, "sleep", "300"); out != "" {
		t.Fatalf("start tmux session %s: %s", name, out)
	}
}

func workSession() *manifest.Manifest {
	return &manifest.Manifest{SessionID: "id", Name: "work", Tmux: manifest.Tmux{SessionName: "work"}}
}

func sessionsOf(server func(...string) string) []string {
	return strings.Fields(server("list-sessions", "-F", "#{session_name}"))
}

func TestKillTmuxAndProcessGroup_StopsOnlyTheArchivedSession(t *testing.T) {
	agm, personal := tmuxServers(t)
	startSession(t, agm, "work")
	startSession(t, agm, "work-next")
	startSession(t, personal, "work")

	if err := killTmuxAndProcessGroup(workSession()); err != nil {
		t.Fatal(err)
	}

	if got := sessionsOf(agm); !slices.Equal(got, []string{"work-next"}) {
		t.Errorf("agm sessions = %v, want only work-next", got)
	}
	if got := sessionsOf(personal); !slices.Equal(got, []string{"work"}) {
		t.Errorf("personal sessions = %v, want the person's own session untouched", got)
	}
}

// By the time a session is archived it has often ended already.
func TestKillTmuxAndProcessGroup_EndedSessionDoesNotStopOneWithALongerName(t *testing.T) {
	agm, _ := tmuxServers(t)
	startSession(t, agm, "work-next")

	if err := killTmuxAndProcessGroup(workSession()); err != nil {
		t.Fatal(err)
	}

	if got := sessionsOf(agm); !slices.Equal(got, []string{"work-next"}) {
		t.Errorf("agm sessions = %v, want work-next still running", got)
	}
}

func TestCheckActiveTmuxBlock_IgnoresASessionWithALongerName(t *testing.T) {
	agm, _ := tmuxServers(t)
	startSession(t, agm, "work-next")
	ended := workSession()
	if err := checkActiveTmuxBlock(ended, false); err != nil {
		t.Errorf("an ended session cannot be archived because of work-next: %v", err)
	}
	startSession(t, agm, "work")
	if err := checkActiveTmuxBlock(ended, false); err == nil {
		t.Error("a running session was not protected")
	}
}

// "It ended already" and "tmux could not tell" are different answers.
func TestKillTmuxAndProcessGroup_ReportsOnlyWhatItCouldNotEstablish(t *testing.T) {
	tmuxServers(t)
	if err := killTmuxAndProcessGroup(workSession()); err != nil {
		t.Errorf("no server runs, so nothing is left to stop: %v", err)
	}

	// Longer than a socket address can be, so tmux cannot even ask.
	t.Setenv("AGM_TMUX_SOCKET", filepath.Join(t.TempDir(), strings.Repeat("x", 200)))
	if err := killTmuxAndProcessGroup(workSession()); err == nil {
		t.Error("tmux could not reach its socket, and nobody hears about it")
	}
}
