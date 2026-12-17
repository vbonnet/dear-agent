package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/permissionparity/agygate"
)

// TestMain keeps every AGY launch in this package's tests away from the real
// AGY hooks file and AGM gate storage.
func TestMain(m *testing.M) {
	gateDir, err := os.MkdirTemp("", "agm-agy-gate-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "create temp AGY gate dir: %v\n", err)
		os.Exit(1)
	}
	if err := agygate.IsolateForTests(gateDir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(gateDir)
	os.Exit(code)
}

func TestMainRoutesAgyPermissionGateBeforeCobra(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping smoke test in short mode")
	}
	binPath := filepath.Join(t.TempDir(), "agm")
	if out, err := exec.Command("go", "build", "-o", binPath, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}
	root := filepath.Join(t.TempDir(), "agy")
	if _, err := agygate.EnsurePolicy(root, "worker", "auto", []string{"Bash(git:*)"}); err != nil {
		t.Fatal(err)
	}
	run := func(env []string, payload string) (int, string) {
		cmd := exec.Command(binPath, agygate.HookProtocol)
		cmd.Env = append([]string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}, env...)
		cmd.Stdin = strings.NewReader(payload)
		out, err := cmd.Output()
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), string(out)
		}
		if err != nil {
			t.Fatalf("run gate: %v", err)
		}
		return 0, string(out)
	}
	session := []string{"AGM_SESSION_NAME=worker", "AGM_AGY_GATE_ROOT=" + root}
	if code, out := run(nil, `{"tool_name":"Bash","tool_input":{"command":"rm -rf ~"}}`); code != 0 || out != "" {
		t.Fatalf("outside AGM: code=%d out=%q, want silent pass-through", code, out)
	}
	if code, _ := run(session, `{"tool_name":"Bash","tool_input":{"command":"git status"}}`); code != 0 {
		t.Fatalf("allowed call exit = %d", code)
	}
	if code, out := run(session, `{"tool_name":"Bash","tool_input":{"command":"rm -rf ~"}}`); code != 2 || !strings.Contains(out, `"deny"`) {
		t.Fatalf("denied call: code=%d out=%q", code, out)
	}
}
