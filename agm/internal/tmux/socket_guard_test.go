package tmux

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stubProbes replaces the liveness probes for the duration of a test so the
// CleanStaleSocket decision ladder can be exercised without a real server.
func stubProbes(t *testing.T, dialable, tmuxOK bool, pids []int, pidErr error) {
	t.Helper()
	origDial, origCmd, origPIDs := probeDialable, probeTmuxCommand, probeServerPIDs
	t.Cleanup(func() {
		probeDialable, probeTmuxCommand, probeServerPIDs = origDial, origCmd, origPIDs
	})
	probeDialable = func(string) bool { return dialable }
	probeTmuxCommand = func(string) bool { return tmuxOK }
	probeServerPIDs = func(string) ([]int, error) { return pids, pidErr }
}

// newSocketFile creates a real Unix socket file at a short path. macOS caps
// sockaddr_un paths at ~104 bytes, which t.TempDir() can exceed.
func newSocketFile(t *testing.T) (path string, closeFn func()) {
	t.Helper()
	// Not t.TempDir(): macOS caps sockaddr_un paths near 104 bytes and the
	// per-test temp path overflows it ("invalid argument" on bind).
	dir, err := os.MkdirTemp("/tmp", "agmsock") //nolint:usetesting // see above
	require.NoError(t, err)
	path = filepath.Join(dir, "s.sock")

	ln, err := net.Listen("unix", path)
	require.NoError(t, err)

	return path, func() {
		ln.Close()
		os.RemoveAll(dir)
	}
}

// TestCleanStaleSocket_KeepsSocketWhenServerBound is the ce-7ep9 regression
// test. A dial that fails while a live server is bound must NOT delete the
// socket: unlinking it strands that server's sessions permanently.
func TestCleanStaleSocket_KeepsSocketWhenServerBound(t *testing.T) {
	path, cleanup := newSocketFile(t)
	defer cleanup()
	t.Setenv("AGM_TMUX_SOCKET", path)

	// Both reachability probes fail (busy/backlogged server), but the process
	// table proves a server is bound.
	stubProbes(t, false, false, []int{4242}, nil)

	err := CleanStaleSocket()

	var lsb *LiveServerBoundError
	require.ErrorAs(t, err, &lsb, "should report the orphaned-server state")
	assert.Equal(t, []int{4242}, lsb.PIDs)
	assert.NotContains(t, err.Error(), "kill 4242", "a busy server must not be treated as disposable")
	assert.Contains(t, err.Error(), "socket was retained")

	assert.FileExists(t, path, "socket must survive: deleting it orphans the live server")
}

// A dial can lose a race with a loaded server. tmux answering is proof of life,
// so the socket stays and no process scan is needed.
func TestCleanStaleSocket_KeepsSocketWhenTmuxAnswers(t *testing.T) {
	path, cleanup := newSocketFile(t)
	defer cleanup()
	t.Setenv("AGM_TMUX_SOCKET", path)

	scanned := false
	stubProbes(t, false, true, nil, nil)
	origPIDs := probeServerPIDs
	t.Cleanup(func() { probeServerPIDs = origPIDs })
	probeServerPIDs = func(string) ([]int, error) { scanned = true; return nil, nil }

	require.NoError(t, CleanStaleSocket())
	assert.FileExists(t, path, "socket must survive when tmux answers")
	assert.False(t, scanned, "should short-circuit before the process scan")
}

// The happy path: unreachable AND nothing bound is the only case that deletes.
func TestCleanStaleSocket_RemovesProvenStaleSocket(t *testing.T) {
	path, cleanup := newSocketFile(t)
	defer cleanup()
	t.Setenv("AGM_TMUX_SOCKET", path)

	stubProbes(t, false, false, nil, nil)

	require.NoError(t, CleanStaleSocket())
	assert.NoFileExists(t, path, "a provably stale socket should be removed")
}

// If the process scan fails, staleness is unproven. Refusing to delete costs a
// retry; deleting wrongly costs the sessions.
func TestCleanStaleSocket_RefusesWhenScanFails(t *testing.T) {
	path, cleanup := newSocketFile(t)
	defer cleanup()
	t.Setenv("AGM_TMUX_SOCKET", path)

	stubProbes(t, false, false, nil, errors.New("ps unavailable"))

	err := CleanStaleSocket()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refusing to remove socket")
	assert.FileExists(t, path, "socket must survive an inconclusive scan")
}

// ServerAliveOrRecover must preserve inconclusive cleanup errors instead of
// replacing them with generic removal advice.
func TestServerAliveOrRecover_PreservesUnresponsiveServerError(t *testing.T) {
	path, cleanup := newSocketFile(t)
	defer cleanup()
	t.Setenv("AGM_TMUX_SOCKET", path)

	stubProbes(t, false, false, []int{4242}, nil)

	err := ServerAliveOrRecover()

	var lsb *LiveServerBoundError
	require.ErrorAs(t, err, &lsb, "unresponsive-server error must survive ServerAliveOrRecover")
	assert.NotContains(t, err.Error(), "rm -f", "must never advise removing an existing socket")
	assert.FileExists(t, path)
}

func TestServerAliveOrRecover_PreservesScanFailure(t *testing.T) {
	path, cleanup := newSocketFile(t)
	defer cleanup()
	t.Setenv("AGM_TMUX_SOCKET", path)

	stubProbes(t, false, false, nil, errors.New("ps unavailable"))

	err := ServerAliveOrRecover()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refusing to remove socket")
	assert.NotContains(t, err.Error(), "rm -f")
	assert.FileExists(t, path)
}

func TestDetectOrphanedServer(t *testing.T) {
	t.Setenv("AGM_TMUX_SOCKET", "/tmp/agm-detect-test.sock")

	t.Run("reachable server is not orphaned", func(t *testing.T) {
		stubProbes(t, true, false, []int{99}, nil)
		got, err := DetectOrphanedServer()
		require.NoError(t, err)
		assert.Nil(t, got)
	})

	t.Run("no socket and no server is not orphaned", func(t *testing.T) {
		stubProbes(t, false, false, nil, nil)
		got, err := DetectOrphanedServer()
		require.NoError(t, err)
		assert.Nil(t, got)
	})

	t.Run("unreachable with live server is orphaned", func(t *testing.T) {
		stubProbes(t, false, false, []int{7333, 79020}, nil)
		got, err := DetectOrphanedServer()
		require.NoError(t, err)
		require.NotNil(t, got, "socket gone + server alive is the ce-7ep9 state")
		assert.Equal(t, []int{7333, 79020}, got.PIDs)
	})
}

func TestIsTmuxCommand(t *testing.T) {
	for _, tc := range []struct {
		arg0 string
		want bool
	}{
		{"tmux", true},
		{"/opt/homebrew/bin/tmux", true},
		{"/usr/bin/tmux", true},
		{"tmuxinator", false},
		{"/usr/bin/tmuxp", false},
		{"vim", false},
	} {
		assert.Equal(t, tc.want, isTmuxCommand(tc.arg0), "arg0=%s", tc.arg0)
	}
}

func TestProcessExited(t *testing.T) {
	assert.True(t, processExited(os.ErrNotExist))
	assert.True(t, processExited(syscall.ESRCH))
	assert.False(t, processExited(errors.New("permission denied")))
}

func TestTmuxServerOwnsSocket_ExcludesAttachedClient(t *testing.T) {
	path := "/tmp/agm.sock"
	assert.True(t, tmuxServerOwnsSocket([]string{"tmux", "-S", path, "server"}, path))
	assert.False(t, tmuxServerOwnsSocket([]string{"tmux", "-S", path, "attach-session", "-t", "work"}, path))
	assert.False(t, tmuxServerOwnsSocket([]string{"tmux", "-S", path + ".bak", "server"}, path))
}

// TestFindServerPIDs_RealServer proves the process scan against a real tmux
// server, and — critically — that it still finds the server after the socket
// file has been unlinked. That is the state no socket-based probe can see.
func TestFindServerPIDs_RealServer(t *testing.T) {
	// This regression is intentionally enabled in Linux integration CI, which
	// installs tmux but does not opt into the package's broader tmux suite.
	// Only the explicit macOS skip gate or a missing binary suppresses it.
	if !isTmuxAvailable() {
		t.Skip("tmux process-scan integration is unavailable")
	}

	// The whitespace exercises the lossless argv path. ps's display-oriented
	// command column cannot preserve this as one -S argument.
	dir, err := os.MkdirTemp("/tmp", "agm real") //nolint:usetesting // sockaddr_un path limit, see newSocketFile
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "r.sock")

	session := fmt.Sprintf("ce7ep9-%d", os.Getpid())
	require.NoError(t, exec.Command("tmux", "-S", sock, "new-session", "-d",
		"-s", session, "sleep", "120").Run())
	unlinked := false
	var serverPID int
	t.Cleanup(func() {
		if !unlinked {
			_ = exec.Command("tmux", "-S", sock, "kill-server").Run()
			return
		}
		// Only signal the server identified by our private socket, never
		// a PID returned by the discovery function under test.
		if process, err := os.FindProcess(serverPID); err == nil {
			_ = process.Kill()
		}
	})
	out, err := exec.Command("tmux", "-S", sock, "display-message", "-p", "-t", session, "#{pid}").Output()
	require.NoError(t, err)
	_, err = fmt.Sscan(string(out), &serverPID)
	require.NoError(t, err)
	require.Greater(t, serverPID, 1)

	// An unrelated client can exit between ps and reading its argv. Retry
	// inconclusive scans only. A successful scan must be correct immediately.
	scan := func(path string) []int {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			pids, err := FindServerPIDs(path)
			if err == nil {
				return pids
			}
			if time.Now().After(deadline) {
				t.Fatalf("scan of %q stayed inconclusive: %v", path, err)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	require.Equal(t, []int{serverPID}, scan(sock), "must identify the live server")
	assert.Empty(t, scan(sock+".bak"), "must match whole argv tokens, not prefixes")

	require.NoError(t, os.Remove(sock))
	unlinked = true
	assert.False(t, socketDialable(sock), "socket is gone, so unreachable")
	assert.Equal(t, []int{serverPID}, scan(sock), "must identify the same server after unlink")
}
