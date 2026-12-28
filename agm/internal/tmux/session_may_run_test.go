package tmux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestSessionMayRunPreservesCallerDeadline(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "unavailable")
	if err := os.WriteFile(socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGM_TMUX_SOCKET", socket)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\necho 'server exited unexpectedly' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 125*time.Millisecond)
	defer cancel()
	mayRun, err := SessionMayRun(ctx, "work")
	if !mayRun || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("could not confirm shutdown before caller deadline: mayRun=%v, err=%v", mayRun, err)
	}
}

// A tmux server ends with its last session. A question that arrives while it is
// ending gets no answer, and the next one does.
func TestSessionMayRun_AsksAgainWhenTheServerEndsMeanwhile(t *testing.T) {
	const ending = "echo 'server exited unexpectedly' >&2; exit 1"
	for name, tc := range map[string]struct {
		next   string // what tmux does when it is asked again
		mayRun bool
		err    string
	}{
		"and is gone":               {"echo 'no server running on /tmp/agm.sock' >&2; exit 1", false, ""},
		"and another one took over": {"exit 0", true, ""},
		"again and again":           {ending, true, "server exited unexpectedly"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			socket, asked := filepath.Join(dir, "agm.sock"), filepath.Join(dir, "asked")
			if err := os.WriteFile(socket, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AGM_TMUX_SOCKET", socket)
			stub := fmt.Sprintf("#!/bin/sh\nif [ -e '%s' ]; then %s; fi\n: > '%s'\n%s\n", asked, tc.next, asked, ending)
			if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(stub), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

			begin := time.Now()
			mayRun, err := SessionMayRun(t.Context(), "work")

			if mayRun != tc.mayRun {
				t.Errorf("may run = %v, want %v", mayRun, tc.mayRun)
			}
			if (err != nil) != (tc.err != "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("err = %v, want %q", err, tc.err)
			}
			if took := time.Since(begin); took > 5*time.Second {
				t.Errorf("answered after %v", took)
			}
		})
	}
}

// Two servers exit while answering. Only the next query can confirm shutdown.
// The client always replies immediately so only the retry waits advance the test clock.
func TestSessionMayRun_RejectsALateAnswerAfterServerExit(t *testing.T) {
	dir := t.TempDir()
	socket := filepath.Join(dir, "agm.sock")
	if err := os.WriteFile(socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGM_TMUX_SOCKET", socket)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	client := `#!/bin/sh
if [ -e "$AGM_TMUX_SOCKET.retried" ]; then
    echo 'no server running' >&2
    exit 1
fi
if [ -e "$AGM_TMUX_SOCKET.asked" ]; then
    : > "$AGM_TMUX_SOCKET.retried"
else
    : > "$AGM_TMUX_SOCKET.asked"
fi
echo 'server exited unexpectedly' >&2
exit 1
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(client), 0o755); err != nil {
		t.Fatal(err)
	}
	old := GetTimeout()
	// A single retry fits. Giving each attempt a fresh budget would also
	// admit the next answer and incorrectly authorize cleanup.
	const budget = serverEndingPause + serverEndingPause/2
	SetTimeout(budget)
	t.Cleanup(func() { SetTimeout(old) })

	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		mayRun, err := SessionMayRun(t.Context(), "work")
		if _, err := os.Stat(socket + ".retried"); err != nil {
			t.Fatalf("the query never reached the replacement server: %v", err)
		}
		var timeout *TimeoutError
		if !mayRun || !errors.As(err, &timeout) || time.Since(start) != budget {
			t.Fatalf("want a shared %v timeout, got mayRun=%v, err=%v after %v", budget, mayRun, err, time.Since(start))
		}
		if mayRun, err := SessionMayRun(t.Context(), "work"); mayRun || err != nil {
			t.Fatalf("fresh query could not confirm shutdown: mayRun=%v, err=%v", mayRun, err)
		}
	})
}
