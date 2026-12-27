package harnessexec

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/permissionparity/agygate"
	"github.com/vbonnet/dear-agent/agm/internal/rbac"
	"github.com/vbonnet/dear-agent/pkg/override"
)

func isolateAgyGate(t *testing.T) (root, hooksFile string) {
	t.Helper()
	dir := t.TempDir()
	root = filepath.Join(dir, "agy")
	hooksFile = filepath.Join(dir, "gemini", "config", "hooks.json")
	t.Setenv("AGM_AGY_GATE_ROOT", root)
	t.Setenv("AGM_AGY_HOOKS_FILE", hooksFile)
	t.Setenv("AGM_STATE_DIR", t.TempDir())
	original := executablePath
	t.Cleanup(func() { executablePath = original })
	executablePath = func() (string, error) { return "/opt/agm/bin/agm", nil }
	return root, hooksFile
}

// stubAgyExec stops a launch at the point where AGY would replace the executor.
func stubAgyExec(t *testing.T, execed func(argv, environ []string)) {
	t.Helper()
	originalLookPath := lookPathInEnvironment
	originalChdir := changeDirectory
	originalReplace := replaceProcess
	originalCommit := commitLaunchOverrideProofs
	t.Cleanup(func() {
		lookPathInEnvironment = originalLookPath
		changeDirectory = originalChdir
		replaceProcess = originalReplace
		commitLaunchOverrideProofs = originalCommit
	})
	lookPathInEnvironment = func(string, []string) (string, error) { return "/usr/local/bin/agy", nil }
	changeDirectory = func(string) error { return nil }
	commitLaunchOverrideProofs = func(string, ...override.AuthorizationProof) error { return nil }
	replaceProcess = func(_ string, argv, environ []string) error {
		execed(argv, environ)
		return errors.New("fixture exec returned")
	}
}

func TestPrepareAgyCommandInstallsGateForBypassModes(t *testing.T) {
	for _, mode := range []string{"auto", "dangerously-skip-permissions"} {
		t.Run(mode, func(t *testing.T) {
			root, hooksFile := isolateAgyGate(t)
			prepared, err := PrepareAgyCommand(AgyLaunch{
				SessionName: "agy-worker", WorkDir: t.TempDir(), Permission: mode,
				PermissionAllow: []string{"Bash(git:*)"},
			}, os.Environ())
			if err != nil {
				t.Fatalf("PrepareAgyCommand() error = %v", err)
			}
			t.Cleanup(func() { _ = prepared.Cancel() })
			policy, err := agygate.LoadPolicy(root, "agy-worker")
			if err != nil {
				t.Fatal(err)
			}
			if !policy.Gated || policy.Mode != mode || !slices.Equal(policy.Allow, []string{"Bash(git:*)"}) {
				t.Fatalf("policy = %+v", policy)
			}
			if err := agygate.VerifyUserHook(hooksFile, "/opt/agm/bin/agm"); err != nil {
				t.Fatalf("gate not registered: %v", err)
			}
		})
	}
}

func TestPrepareAgyCommandLeavesHooksAloneWithPrompts(t *testing.T) {
	root, hooksFile := isolateAgyGate(t)
	prepared, err := PrepareAgyCommand(AgyLaunch{
		SessionName: "agy-default", WorkDir: t.TempDir(), Permission: "default",
	}, os.Environ())
	if err != nil {
		t.Fatalf("PrepareAgyCommand() error = %v", err)
	}
	t.Cleanup(func() { _ = prepared.Cancel() })
	policy, err := agygate.LoadPolicy(root, "agy-default")
	if err != nil {
		t.Fatal(err)
	}
	if policy.Gated {
		t.Fatalf("default-mode policy is gated: %+v", policy)
	}
	if !slices.Equal(policy.Allow, rbac.DefaultPermissions) {
		t.Fatalf("nil allowlist did not fall back to AGM defaults: %v", policy.Allow)
	}
	if _, err := os.Stat(hooksFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("default-mode launch touched AGY hooks (stat err = %v)", err)
	}
}

func TestPrepareAgyCommandStopsWhenGateCannotInstall(t *testing.T) {
	_, hooksFile := isolateAgyGate(t)
	if err := os.MkdirAll(filepath.Dir(hooksFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hooksFile, []byte(`{"hooks":`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := PrepareAgyCommand(AgyLaunch{
		SessionName: "agy-worker", WorkDir: t.TempDir(), Permission: "auto",
	}, os.Environ())
	if err == nil || !strings.Contains(err.Error(), "AGY permission gate") {
		t.Fatalf("PrepareAgyCommand() error = %v, want gate failure", err)
	}
}

// The caller hands over the environment AGY will run with. The gate belongs
// there, not where the preparing process happens to look.
func TestPrepareAgyCommandInstallsTheGateWhereAgyWillRun(t *testing.T) {
	ownRoot, ownHooks := isolateAgyGate(t)
	dir := t.TempDir()
	root, hooksFile := filepath.Join(dir, "agy"), filepath.Join(dir, "hooks.json")
	prepared, err := PrepareAgyCommand(AgyLaunch{
		SessionName: "agy-worker", WorkDir: t.TempDir(), Permission: "auto",
	}, []string{"HOME=" + dir, "AGM_AGY_GATE_ROOT=" + root, "AGM_AGY_HOOKS_FILE=" + hooksFile})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = prepared.Cancel() })
	if _, err := agygate.LoadPolicy(root, "agy-worker"); err != nil {
		t.Errorf("no policy where AGY's hook looks: %v", err)
	}
	if err := agygate.VerifyUserHook(hooksFile, "/opt/agm/bin/agm"); err != nil {
		t.Errorf("gate not registered in the hooks AGY reads: %v", err)
	}
	for _, path := range []string{ownRoot, ownHooks} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s was touched (stat err = %v)", path, err)
		}
	}
}

// The executor runs in a tmux pane whose server may have been started with
// another policy root. The gate it checks and the one the hook reads must both
// be the one this launch installed, for a new session and for a resumed one.
func TestAgyHandoffCarriesTheGateToTheExecutor(t *testing.T) {
	for name, conversation := range map[string]string{"create": "", "resume": "agy-conversation"} {
		t.Run(name, func(t *testing.T) {
			root, _ := isolateAgyGate(t)
			workDir := t.TempDir()
			prepared, err := PrepareAgyCommand(AgyLaunch{
				SessionName: "agy-worker", WorkDir: workDir, Permission: "auto",
				ConversationID: conversation, PermissionAllow: []string{"Bash(git status:*)"},
			}, os.Environ())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = prepared.Cancel() })
			arguments := []string{
				"--handoff", prepared.path, "--session", "agy-worker", "--workdir", workDir,
				"--permission", "auto", "--conversation", conversation,
			}

			t.Setenv("AGM_AGY_GATE_ROOT", t.TempDir())
			t.Setenv("AGM_AGY_HOOKS_FILE", filepath.Join(t.TempDir(), "hooks.json"))
			t.Setenv(agygate.SessionEnv, "older-session")
			var launched map[string]string
			stubAgyExec(t, func(_, environ []string) { launched = environmentMap(environ) })
			if err := Run(AgyProtocol, arguments); err == nil || !strings.Contains(err.Error(), "fixture exec returned") {
				t.Fatalf("Run() error = %v, want the launch to reach AGY", err)
			}
			if launched["AGM_AGY_GATE_ROOT"] != root {
				t.Fatalf("AGY got policy root %q, want %q", launched["AGM_AGY_GATE_ROOT"], root)
			}
			for command, want := range map[string]string{"git status": "allow", "rm -rf /": "deny"} {
				if got := hookDecision(t, launched, command); got != want {
					t.Errorf("%q in the launched session: %s, want %s", command, got, want)
				}
			}
		})
	}
}

func hookDecision(t *testing.T, environ map[string]string, command string) string {
	t.Helper()
	payload := `{"toolCall":{"name":"run_command","args":{"CommandLine":"` + command + `"}}}`
	var stdout bytes.Buffer
	agygate.RunHook(strings.NewReader(payload), &stdout, io.Discard, func(name string) string { return environ[name] })
	var output struct {
		Decision string `json:"decision"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
		t.Fatalf("decode decision %q: %v", stdout.String(), err)
	}
	return output.Decision
}

func TestOnlyAgyLaunchesCarryTheGatedSession(t *testing.T) {
	parent := []string{"HOME=/home/op", agygate.SessionEnv + "=agy-parent"}
	for name, environ := range map[string][]string{
		"claude": ClaudeEnvironment(parent, ClaudeLaunch{SessionName: "child"}, ""),
		"codex":  CodexEnvironment(parent, "child"),
	} {
		if got, ok := environmentMap(environ)[agygate.SessionEnv]; ok {
			t.Errorf("%s inherited the gated session %q", name, got)
		}
	}
}

func TestRunAgyRefusesBypassWithoutGate(t *testing.T) {
	_, hooksFile := isolateAgyGate(t)
	workDir := t.TempDir()
	var execed []string
	stubAgyExec(t, func(argv, _ []string) { execed = argv })
	args := []string{"--session", "agy-worker", "--workdir", workDir, "--permission", "auto"}

	// No policy at all: refuse before exec.
	if err := Run(AgyProtocol, args); err == nil || !strings.Contains(err.Error(), "refusing to launch AGY without prompts") {
		t.Fatalf("Run() without gate error = %v", err)
	}
	if execed != nil {
		t.Fatalf("agy was executed without a gate: %v", execed)
	}

	if err := installAgyPermissionGate(AgyLaunch{SessionName: "agy-worker", Permission: "auto"}, "/opt/agm/bin/agm", os.Environ()); err != nil {
		t.Fatal(err)
	}
	if err := Run(AgyProtocol, args); err == nil || !strings.Contains(err.Error(), "fixture exec returned") {
		t.Fatalf("Run() with gate error = %v", err)
	}
	if !slices.Contains(execed, "--dangerously-skip-permissions") {
		t.Fatalf("gated launch argv = %v", execed)
	}

	// The gate removed from AGY's hooks after preparation: refuse again.
	execed = nil
	if err := os.Remove(hooksFile); err != nil {
		t.Fatal(err)
	}
	if err := Run(AgyProtocol, args); err == nil || !strings.Contains(err.Error(), "refusing to launch AGY without prompts") {
		t.Fatalf("Run() after gate removal error = %v", err)
	}
	if execed != nil {
		t.Fatalf("agy was executed after the gate was removed: %v", execed)
	}

	// A policy written for a different mode does not cover a bypass launch.
	if err := installAgyPermissionGate(AgyLaunch{SessionName: "agy-worker", Permission: "default"}, "/opt/agm/bin/agm", os.Environ()); err != nil {
		t.Fatal(err)
	}
	if err := Run(AgyProtocol, args); err == nil || !strings.Contains(err.Error(), "refusing to launch AGY without prompts") {
		t.Fatalf("Run() with ungated policy error = %v", err)
	}
}
