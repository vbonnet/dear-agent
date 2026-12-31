//go:build unix

package claudecli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// A Linux container may have no init process to reap orphans. Signal 0
// still succeeds for a zombie, but the child has already stopped executing.
func childStopped(pid int) bool {
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return true
	}
	if runtime.GOOS != "linux" {
		return false
	}
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return false // An unreadable status is not evidence that the child exited.
	}
	for line := range strings.SplitSeq(string(status), "\n") {
		if state, ok := strings.CutPrefix(line, "State:"); ok {
			fields := strings.Fields(state)
			return len(fields) > 0 && fields[0] == "Z"
		}
	}
	return false
}

// Start an owned child and deliberately defer Wait, so the child stays
// unreaped without depending on the container's init process.
func TestUnreapedChildCountsAsStopped(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux exposes zombie state through /proc")
	}
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Wait() }()
	deadline := time.Now().Add(5 * time.Second)
	for !childStopped(cmd.Process.Pid) {
		if time.Now().After(deadline) {
			t.Fatal("an exited but unreaped child was reported as running")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRunningChildIsNotMistakenForAnExit(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	if childStopped(cmd.Process.Pid) {
		t.Fatal("a live child was reported as stopped")
	}
}

// waitGone polls until the fixture's background process stops.
func waitGone(t *testing.T, recDir string) {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(readRec(t, recDir, "bgpid")))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if childStopped(pid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Errorf("background process %d outlived the CLI", pid)
}

func TestRunCancellationKillsUncooperativeGroup(t *testing.T) {
	// Wait for the CLI to launch its child before canceling. A fixed
	// startup delay can expire before the child exists on a busy runner.
	rec := installFakeClaude(t, `trap '' INT; sleep 30 & echo $! > "$REC/bgpid"; wait`)
	c := New(Config{Timeout: 30 * time.Second, GracePeriod: 200 * time.Millisecond})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.Run(ctx, Request{Prompt: "x", Schema: json.RawMessage(testSchema)})
		done <- err
	}()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if b, err := os.ReadFile(filepath.Join(rec, "bgpid")); err == nil && strings.HasSuffix(string(b), "\n") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("CLI did not launch its child")
		}
		select {
		case err := <-done:
			t.Fatalf("CLI exited before launching its child: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want cancellation, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancellation did not escalate after the grace period")
	}
	waitGone(t, rec)
}

func TestRunKeepsResultWhenBackgroundProcessLingers(t *testing.T) {
	// A hook or background process that keeps the CLI's stdout open must
	// neither stall the call nor discard a valid result.
	rec := installFakeClaude(t, `sleep 30 & echo $! > "$REC/bgpid"
echo '{"type":"result","subtype":"success","is_error":false,"structured_output":{"answer":"ok"}}'`)
	c := New(Config{GracePeriod: 5 * time.Second})
	start := time.Now()
	res, err := c.Run(context.Background(), Request{Prompt: "x", Schema: json.RawMessage(testSchema)})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if string(res.Structured) != `{"answer":"ok"}` {
		t.Errorf("structured = %s", res.Structured)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("lingering process stalled the call for %s", elapsed)
	}
	waitGone(t, rec)
}

const fullHelp = `Usage: claude [options] [command] [prompt]
Options:
  --disable-slash-commands              Disable all skills and commands
  --json-schema <schema>                JSON Schema for structured output
  --no-session-persistence              Don't save sessions to disk
  --safe-mode                           Start with all customizations disabled
  --setting-sources <sources>           Comma-separated list of setting sources
  --strict-mcp-config                   Only use built-in MCP servers
  --tools <tools...>                    Built-in tools to make available
`

func TestAvailableProbesRequiredOptions(t *testing.T) {
	t.Run("all listed", func(t *testing.T) {
		installFakeClaude(t, "cat <<'EOF'\n"+fullHelp+"EOF")
		if err := New(Config{}).Available(); err != nil {
			t.Fatalf("Available: %v", err)
		}
	})
	t.Run("wrapped option with CRLF", func(t *testing.T) {
		help := strings.Replace(fullHelp, "--tools <tools...>", "--tools\n      <tools...>", 1)
		installFakeClaude(t, "cat <<'EOF'\n"+strings.ReplaceAll(help, "\n", "\r\n")+"EOF")
		if err := New(Config{}).Available(); err != nil {
			t.Fatalf("Available: %v", err)
		}
	})
	t.Run("old CLI", func(t *testing.T) {
		old := strings.ReplaceAll(fullHelp, "  --safe-mode ", "  --verbose ")
		old = strings.ReplaceAll(old, "--json-schema <schema>", "--debug <filter>      ")
		installFakeClaude(t, "cat <<'EOF'\n"+old+"EOF")
		err := New(Config{}).Available()
		if !errors.Is(err, ErrUnsupportedCLI) {
			t.Fatalf("want ErrUnsupportedCLI, got %v", err)
		}
		if !strings.Contains(err.Error(), "--safe-mode") || !strings.Contains(err.Error(), "--json-schema") {
			t.Errorf("error should name the missing options: %v", err)
		}
	})
	t.Run("only starts a wrapped description line", func(t *testing.T) {
		// The real help wraps --restricted's description so that a
		// continuation line starts with --strict-mcp-config.
		wrapped := strings.ReplaceAll(fullHelp, "  --strict-mcp-config ", "  --verbose           ") +
			"  --restricted                          Restricted mode: add\n" +
			"                                        --strict-mcp-config to skip MCP servers\n"
		installFakeClaude(t, "cat <<'EOF'\n"+wrapped+"EOF")
		err := New(Config{}).Available()
		if !errors.Is(err, ErrUnsupportedCLI) || !strings.Contains(err.Error(), "--strict-mcp-config") {
			t.Fatalf("want ErrUnsupportedCLI naming --strict-mcp-config, got %v", err)
		}
	})
	t.Run("mentioned only in prose", func(t *testing.T) {
		prose := strings.ReplaceAll(fullHelp, "  --safe-mode ", "  --verbose ") + "  --restricted   add --safe-mode too\n"
		installFakeClaude(t, "cat <<'EOF'\n"+prose+"EOF")
		if err := New(Config{}).Available(); !errors.Is(err, ErrUnsupportedCLI) {
			t.Fatalf("want ErrUnsupportedCLI, got %v", err)
		}
	})
}

// TestLiveCLIIgnoresUserSettings runs the real claude binary, offline, to
// check that a user settings file cannot choose the credential or endpoint.
// It points CLAUDE_CONFIG_DIR at a temp dir whose settings.json has an
// apiKeyHelper and an env.ANTHROPIC_BASE_URL aimed at a local listener, and
// routes everything else to a dead proxy, so no request leaves the machine.
// Opt in with CLAUDECLI_LIVE_TEST=1.
func TestLiveCLIIgnoresUserSettings(t *testing.T) {
	if os.Getenv("CLAUDECLI_LIVE_TEST") != "1" {
		t.Skip("set CLAUDECLI_LIVE_TEST=1 to run against the installed claude binary")
	}
	if _, err := exec.LookPath(DefaultBinary); err != nil {
		t.Skip("claude not on PATH")
	}

	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprint(w, `{"type":"error","error":{"type":"invalid_request_error","message":"test listener"}}`)
	}))
	defer srv.Close()

	configDir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "helper-ran")
	helper := filepath.Join(t.TempDir(), "key-helper.sh")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\ntouch "+marker+"\necho sk-ant-api03-FROM-USER-SETTINGS\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	settings := fmt.Sprintf(`{"apiKeyHelper": %q, "env": {"ANTHROPIC_BASE_URL": %q}}`, helper, srv.URL)
	if err := os.WriteFile(filepath.Join(configDir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	t.Setenv("NO_PROXY", "127.0.0.1,localhost")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	_ = os.Unsetenv("CLAUDE_CODE_OAUTH_TOKEN")

	c := New(Config{Model: "haiku", MaxRetries: -1, Timeout: 90 * time.Second, GracePeriod: 2 * time.Second})
	_, err := c.Run(context.Background(), Request{Prompt: "x", Schema: json.RawMessage(testSchema)})
	t.Logf("Run with the package flags: %v", err)
	if _, statErr := os.Stat(marker); statErr == nil {
		t.Error("apiKeyHelper from user settings ran")
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("listener from user settings got %d requests", n)
	}

	// Control: the same call without --setting-sources honours the user
	// settings, which shows the check above can fail.
	args := c.args(testSchema)
	for i := range args {
		if args[i] == "--setting-sources" {
			args = append(args[:i], args[i+2:]...)
			break
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, DefaultBinary, args...)
	cmd.Dir = t.TempDir()
	cmd.Env = childEnv(os.Environ())
	cmd.Stdin = strings.NewReader("x")
	out, _ := cmd.CombinedOutput()
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Errorf("control: user settings were not honoured without --setting-sources; output %s", tail(string(out), 300))
	}
	t.Logf("control: listener got %d requests", requests.Load())
}
