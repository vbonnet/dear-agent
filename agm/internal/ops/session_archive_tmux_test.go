package ops

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/sandboxgc"
	"github.com/vbonnet/dear-agent/agm/internal/tmux"
	"github.com/vbonnet/dear-agent/internal/gittest"
)

// tmuxServers starts AGM's tmux server and a separate default server, the one
// plain `tmux` talks to, both private to the test.
func tmuxServers(t *testing.T) (agm, personal func(args ...string) string) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	// t.TempDir() can be longer than a socket address may be.
	dir, err := os.MkdirTemp("/tmp", "agm-") //nolint:usetesting // socket path-length constraint
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) }) // runs after the servers are gone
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

// workSession has an ID that no command line can hold by accident: an archive
// ends every process whose command line does.
func workSession() *manifest.Manifest {
	return &manifest.Manifest{SessionID: uuid.NewString(), Name: "work", Tmux: manifest.Tmux{SessionName: "work"}}
}

func sessionsOf(server func(...string) string) []string {
	return strings.Fields(server("list-sessions", "-F", "#{session_name}"))
}

func TestKillTmuxAndProcessGroup_StopsOnlyTheArchivedSession(t *testing.T) {
	agm, personal := tmuxServers(t)
	startSession(t, agm, "work")
	startSession(t, agm, "work-next")
	startSession(t, personal, "work")

	if err := killTmuxAndProcessGroup(t.Context(), workSession()); err != nil {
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

	if err := killTmuxAndProcessGroup(t.Context(), workSession()); err != nil {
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
	if err := checkActiveTmuxBlock(t.Context(), ended, false); err != nil {
		t.Errorf("an ended session cannot be archived because of work-next: %v", err)
	}
	startSession(t, agm, "work")
	if err := checkActiveTmuxBlock(t.Context(), ended, false); err == nil {
		t.Error("a running session was not protected")
	}
}

// unreadableSocket makes AGM's tmux server one that tmux cannot ask: the file is
// there, and its path is longer than a socket address can be.
func unreadableSocket(t *testing.T) {
	t.Helper()
	socket := filepath.Join(t.TempDir(), strings.Repeat("x", 200))
	if err := os.WriteFile(socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGM_TMUX_SOCKET", socket)
}

// "It ended already" and "tmux could not tell" are different answers.
func TestKillTmuxAndProcessGroup_ReportsOnlyWhatItCouldNotEstablish(t *testing.T) {
	agm, _ := tmuxServers(t)
	if err := killTmuxAndProcessGroup(t.Context(), workSession()); err != nil {
		t.Errorf("no server ever ran, so nothing is left to stop: %v", err)
	}
	startSession(t, agm, "last")
	agm("kill-server")
	if err := killTmuxAndProcessGroup(t.Context(), workSession()); err != nil {
		t.Errorf("the server has ended, so nothing is left to stop: %v", err)
	}

	unreadableSocket(t)
	if err := killTmuxAndProcessGroup(t.Context(), workSession()); err == nil {
		t.Error("tmux could not reach its socket, and nobody hears about it")
	}
}

func TestCheckActiveTmuxBlock_BlocksWhenTmuxCannotTell(t *testing.T) {
	tmuxServers(t)
	unreadableSocket(t)
	if err := checkActiveTmuxBlock(t.Context(), workSession(), false); err == nil {
		t.Error("the session may still run, and archiving it was allowed")
	}
	if err := checkActiveTmuxBlock(t.Context(), workSession(), true); err != nil {
		t.Errorf("--force must archive anyway: %v", err)
	}
}

// A server that hangs must not hang the archive.
func TestKillTmuxAndProcessGroup_GivesUpOnAHangingServer(t *testing.T) {
	tmuxServers(t)
	if err := os.WriteFile(tmux.GetSocketPath(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stub := t.TempDir()
	if err := os.WriteFile(filepath.Join(stub, "tmux"), []byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stub+string(os.PathListSeparator)+os.Getenv("PATH"))
	limit := tmux.GetTimeout()
	tmux.SetTimeout(200 * time.Millisecond)
	t.Cleanup(func() { tmux.SetTimeout(limit) })

	begin := time.Now()
	if err := killTmuxAndProcessGroup(t.Context(), workSession()); err == nil {
		t.Error("tmux never answered, and nobody hears about it")
	}
	if took := time.Since(begin); took > 2*time.Second {
		t.Errorf("gave up after %v", took)
	}
	var op *OpError
	var timeout *tmux.TimeoutError
	err := checkActiveTmuxBlock(t.Context(), workSession(), false)
	if !errors.As(err, &op) || op.Type != "archive/tmux_state_unknown" || !errors.As(err, &timeout) {
		t.Fatalf("unforced archive must report the server timeout: %v", err)
	}
}

// What a session that may still run is using stays, and the result says so.
func TestArchiveSession_KeepsFoldersOfASessionItCouldNotStop(t *testing.T) {
	for _, tc := range []struct {
		name      string
		stoppable bool
	}{{"stopped", true}, {"live", true}, {"tmux cannot tell", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			agm, _ := tmuxServers(t)
			if tc.name == "live" {
				// A responsive server can have a timeout shorter than the
				// grace period given to the process group.
				startSession(t, agm, "work")
				startSession(t, agm, "work-next")
				old := tmux.GetTimeout()
				tmux.SetTimeout(750 * time.Millisecond)
				t.Cleanup(func() { tmux.SetTimeout(old) })
			}
			if !tc.stoppable {
				unreadableSocket(t)
			}
			repo := newSandboxBranchRepo(t)
			worktree := filepath.Join(t.TempDir(), "work")
			runGit(t, repo, "worktree", "add", "-q", "-b", "work", worktree)

			// Exercise the same sandbox ownership reload as the archive contract.
			storage, err := dolt.NewSQLiteAdapter(filepath.Join(t.TempDir(), "archive.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = storage.Close() })
			m := workSession()
			if tc.name == "live" {
				m.Tmux.SessionName = "" // legacy manifests fall back to Name
			}
			m.SchemaVersion, m.Harness = manifest.SchemaVersion, "agy"
			m.WorkingDirectory, m.Context.Project = worktree, repo
			addArchiveSandbox(t, m)
			sandbox := m.Sandbox.WorkingDir
			if err := storage.CreateSession(m); err != nil {
				t.Fatal(err)
			}
			saved, err := storage.GetSession(m.SessionID)
			if err != nil || saved == nil || ownedSandboxPathForArchive(saved) == "" {
				t.Fatalf("sandbox ownership lost during reload: %v", err)
			}
			base := filepath.Join(os.Getenv("HOME"), ".agm", "sandboxes")
			ctx := &OpContext{
				Storage: archiveReloadStorage{Storage: storage},
				archiveSandboxCleaner: func(id, merged string) (bool, bool, string) {
					return cleanupSandboxDirWithChecker(id, merged, base, idleSandboxChecker(base))
				},
			}
			if !tc.stoppable {
				_, err := ArchiveSession(ctx, &ArchiveSessionRequest{Identifier: m.SessionID})
				var op *OpError
				if !errors.As(err, &op) || op.Type != "archive/tmux_state_unknown" {
					t.Fatalf("archive without force must report an unknown tmux state: %v", err)
				}
			}
			result, err := ArchiveSession(ctx, &ArchiveSessionRequest{Identifier: m.SessionID, Force: true})
			if err != nil {
				t.Fatal(err)
			}

			if tc.name == "live" {
				if got := sessionsOf(agm); !slices.Equal(got, []string{"work-next"}) {
					t.Errorf("after archive, want only work-next, got %v", got)
				}
			}
			data, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			var report struct {
				PostCleanup struct {
					StopError *string `json:"tmux_stop_error"`
				} `json:"post_cleanup"`
			}
			if err := json.Unmarshal(data, &report); err != nil {
				t.Fatal(err)
			}
			warning := report.PostCleanup.StopError
			if tc.stoppable {
				if warning != nil {
					t.Errorf("unexpected post_cleanup.tmux_stop_error: %q", *warning)
				}
			} else if warning == nil || *warning == "" || result.PostCleanup == nil || *warning != result.PostCleanup.TmuxStopError {
				t.Errorf("missing or incorrect post_cleanup.tmux_stop_error in %s", data)
			}
			branches, err := gittest.Command(t, repo, "branch", "--list", "work").Output()
			if err != nil {
				t.Fatal(err)
			}
			if removed := len(branches) == 0; removed != tc.stoppable {
				t.Errorf("branch removed = %v, want %v", removed, tc.stoppable)
			}
			for _, dir := range []string{sandbox, worktree} {
				if _, err := os.Stat(dir); (tc.stoppable && !errors.Is(err, os.ErrNotExist)) || (!tc.stoppable && err != nil) {
					t.Errorf("after archive of stoppable=%v, stat %s: %v, cleanup: %+v", tc.stoppable, dir, err, result.PostCleanup)
				}
			}
		})
	}
}

// This temporary sandbox has no mounts or processes. Keep the normal
// ownership checks and filesystem removal without inspecting the host.
func idleSandboxChecker(base string) *sandboxgc.Checker {
	return &sandboxgc.Checker{
		Base:          base,
		ListMounts:    func(context.Context) ([]string, error) { return nil, nil },
		ListProcPaths: func(context.Context) ([]sandboxgc.ProcPath, error) { return nil, nil },
		Unmount:       func(string) error { return nil },
		Remove:        os.RemoveAll,
	}
}

func addArchiveSandbox(t *testing.T, m *manifest.Manifest) {
	t.Helper()
	merged := filepath.Join(os.Getenv("HOME"), ".agm", "sandboxes", m.SessionID, "merged")
	m.Sandbox = &manifest.SandboxConfig{
		Enabled: true, ID: m.SessionID, Provider: "test", CreatedAt: time.Now(),
		MergedPath: merged, WorkingDir: filepath.Join(merged, "repo0"),
	}
	if err := os.MkdirAll(m.Sandbox.WorkingDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if ownedSandboxPathForArchive(m) == "" {
		t.Fatal("test sandbox must be eligible for cleanup")
	}
}

// A group is signalled as a whole, and a pid that tmux did not report must not
// turn into "every process of the user" (0 and 1 mean that to kill).
func TestTerminateGroup(t *testing.T) {
	for _, pid := range []int{-5, 0, 1} {
		if err := terminateGroup(pid); err == nil {
			t.Errorf("terminateGroup(%d) was not refused", pid)
		}
	}

	leader := exec.Command("sh", "-c", "sleep 300 & wait")
	leader.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	bystander := exec.Command("sleep", "300")
	for _, cmd := range []*exec.Cmd{leader, bystander} {
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	}
	if err := terminateGroup(leader.Process.Pid); err != nil {
		t.Fatal(err)
	}
	_ = leader.Wait() // ended by the signal
	if err := bystander.Process.Signal(syscall.Signal(0)); err != nil {
		t.Errorf("a process outside the group was signalled too: %v", err)
	}
}
