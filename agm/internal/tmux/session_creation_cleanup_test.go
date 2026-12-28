package tmux

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIsMissingSessionOutputRequiresExplicitMissingTarget(t *testing.T) {
	for _, output := range []string{
		"can't find session: missing",
		"no current target",
	} {
		if !isMissingSessionOutput([]byte(output)) {
			t.Fatalf("isMissingSessionOutput(%q) = false, want true", output)
		}
	}
	for _, output := range []string{
		"no server running on /private/tmp/agm.sock",
		"permission denied",
		"failed to connect to server",
		"server exited unexpectedly",
	} {
		if isMissingSessionOutput([]byte(output)) {
			t.Fatalf("operational failure %q was classified as a missing session", output)
		}
	}
}

func TestNewSessionWithIdentityReturnsIDWhenQueuedInitializationFails(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping tmux integration test in short mode (uses global lock)")
	}
	skipIfNoTmux(t)
	socketPath, cleanup := setupTestSocket(t)
	defer cleanup()

	if err := exec.Command("tmux", "-S", socketPath, "new-session", "-d", "-s", "partial-create").Run(); err != nil {
		t.Fatalf("create occupied final name: %v", err)
	}

	identity, err := NewSessionWithIdentity("partial-create", t.TempDir())
	if err == nil {
		t.Fatal("NewSessionWithIdentity() succeeded despite queued set-option failure")
	}
	if !identity.Valid() {
		t.Fatalf("NewSessionWithIdentity() lost partial creation identity: %#v", identity)
	}
	if exists, hasErr := HasSessionIdentityStrict(identity); hasErr != nil || !exists {
		t.Fatalf("partial creation identity = (exists=%v, err=%v), want owned survivor", exists, hasErr)
	}
	if err := KillSessionIdentityChecked(identity); err != nil {
		t.Fatalf("clean up partial creation: %v", err)
	}
	if exists, hasErr := HasSession("partial-create"); hasErr != nil || !exists {
		t.Fatalf("occupied final session = (exists=%v, err=%v), want preserved", exists, hasErr)
	}
}

// Keep a second session on the private socket. If the provisional session
// were the last one, tmux could exit and the strict probe would correctly
// return an operational error instead of proving that the target is gone.
func keepCleanupWitness(t *testing.T, socketPath string) {
	t.Helper()
	const witness = "cleanup-witness"
	out, err := exec.Command("tmux", "-S", socketPath, "new-session", "-d", "-s", witness).CombinedOutput()
	require.NoError(t, err, "create unrelated session: %s", out)
	t.Cleanup(func() {
		exists, err := HasSessionStrict(witness)
		require.NoError(t, err)
		require.True(t, exists, "cleanup removed an unrelated session")
	})
}

func TestSessionIdentityCleansCreationBeforeTokenWrite(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping tmux integration test in short mode (uses global lock)")
	}
	skipIfNoTmux(t)
	socketPath, cleanup := setupTestSocket(t)
	defer cleanup()
	keepCleanupWitness(t, socketPath)

	identity, err := newSessionIdentity()
	if err != nil {
		t.Fatalf("newSessionIdentity() error = %v", err)
	}
	output, err := exec.Command("tmux", "-S", socketPath, "new-session", "-d", "-P", "-F", "#{session_id}", "-s", identity.CreationName).Output()
	if err != nil {
		t.Fatalf("create provisional session: %v", err)
	}
	identity.ID = strings.TrimSpace(string(output))

	exists, err := HasSessionIdentityStrict(identity)
	if err != nil || !exists {
		t.Fatalf("HasSessionIdentityStrict(provisional) = (%v, %v), want (true, nil)", exists, err)
	}
	if err := KillSessionIdentityChecked(identity); err != nil {
		t.Fatalf("KillSessionIdentityChecked(provisional) error = %v", err)
	}
	if exists, err := HasSessionStrict(identity.CreationName); err != nil || exists {
		t.Fatalf("provisional session after cleanup = (%v, %v), want (false, nil)", exists, err)
	}
}

func TestSessionIdentityCleansCreationWhenSessionIDOutputIsLost(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping tmux integration test in short mode (uses global lock)")
	}
	skipIfNoTmux(t)
	socketPath, cleanup := setupTestSocket(t)
	defer cleanup()
	keepCleanupWitness(t, socketPath)

	identity, err := newSessionIdentity()
	if err != nil {
		t.Fatalf("newSessionIdentity() error = %v", err)
	}
	if err := exec.Command("tmux", "-S", socketPath, "new-session", "-d", "-s", identity.CreationName).Run(); err != nil {
		t.Fatalf("create provisional session without captured ID: %v", err)
	}

	if err := KillSessionIdentityChecked(identity); err != nil {
		t.Fatalf("KillSessionIdentityChecked(provisional without ID) error = %v", err)
	}
	if exists, err := HasSessionStrict(identity.CreationName); err != nil || exists {
		t.Fatalf("provisional session after cleanup = (%v, %v), want (false, nil)", exists, err)
	}
}

func TestNewSessionCleansProvisionalSessionWhenFinalNameExists(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping tmux integration test in short mode (uses global lock)")
	}
	skipIfNoTmux(t)
	socketPath, cleanup := setupTestSocket(t)
	defer cleanup()

	if err := exec.Command("tmux", "-S", socketPath, "new-session", "-d", "-s", "occupied").Run(); err != nil {
		t.Fatalf("create occupied session: %v", err)
	}
	if err := NewSession("occupied", t.TempDir()); err == nil {
		t.Fatal("NewSession() succeeded despite occupied final name")
	}
	output, err := exec.Command("tmux", "-S", socketPath, "list-sessions", "-F", "#{session_name}").Output()
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	if got := strings.TrimSpace(string(output)); got != "occupied" {
		t.Fatalf("sessions after failed creation = %q, want only occupied", got)
	}
}
