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
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return exitErr.ExitCode(), string(out)
		}
		if err != nil {
			t.Fatalf("run gate: %v", err)
		}
		return 0, string(out)
	}
	session := []string{agygate.SessionEnv + "=worker", "AGM_AGY_GATE_ROOT=" + root}
	call := func(command string) string {
		return `{"toolCall":{"name":"run_command","args":{"CommandLine":"` + command + `"}}}`
	}
	for _, tc := range []struct {
		name, command, want string
		env                 []string
	}{
		{"outside AGM", "rm -rf ~", `"allow"`, nil},
		{"allowed call", "git status", `"allow"`, session},
		{"denied call", "rm -rf ~", `"deny"`, session},
	} {
		// AGY ignores a hook that exits non-zero, so even a deny exits 0.
		if code, out := run(tc.env, call(tc.command)); code != 0 || !strings.Contains(out, tc.want) {
			t.Errorf("%s: code=%d out=%q, want exit 0 and %s", tc.name, code, out, tc.want)
		}
	}
}
