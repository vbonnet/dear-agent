//go:build integration

package agygate

import (
	"bufio"
	"bytes"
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

	"github.com/vbonnet/dear-agent/agm/internal/shellquote"
	"github.com/vbonnet/dear-agent/internal/gittest"
)

// liveAgyGate opts in to the test that runs the installed, signed-in AGY. It
// spends a few model calls and, while it runs, adds AGM's entry to the real
// user-level hooks file, because AGY reads user hooks from nowhere else.
const liveAgyGate = "AGM_LIVE_AGY"

const liveAgyCallTimeout = 4 * time.Minute

// liveProbe records what the real AGY sent the gate and what the gate said.
type liveProbe struct {
	agy   string
	root  string
	calls string
}

type liveCall struct {
	tool    string
	argKeys []string
	verdict string
}

// TestLiveAgyObeysThePermissionGate proves the parts of the gate only a real
// AGY can prove: that it runs user hooks under --dangerously-skip-permissions,
// sends the payload the gate parses, passes the gate's variables on, and does not
// run a tool the gate denies. Run it after an AGY upgrade:
//
//	AGM_LIVE_AGY=1 go test -tags=integration -count=1 -timeout 30m -v \
//	  -run TestLiveAgy ./agm/internal/permissionparity/agygate
func TestLiveAgyObeysThePermissionGate(t *testing.T) {
	probe := newLiveProbe(t)

	t.Run("a denied write leaves no file", func(t *testing.T) {
		dir := liveWorkspace(t)
		session := "live-agy-denied"
		probe.policy(t, session, "auto", nil)
		output, calls := probe.run(t, dir, session, writePrompt("denied.txt"), "--dangerously-skip-permissions")
		if liveFileExists(t, filepath.Join(dir, "denied.txt")) {
			t.Fatalf("AGY wrote the file although the gate's allowlist is empty; hook calls: %+v\n%s", calls, output)
		}
		if !slices.ContainsFunc(calls, func(c liveCall) bool { return c.verdict == decisionDeny }) {
			t.Fatalf("the file is missing but the gate denied nothing, so this proves nothing; hook calls: %+v\n%s", calls, output)
		}
	})

	t.Run("an allowlisted command runs", func(t *testing.T) {
		dir := liveWorkspace(t)
		session := "live-agy-allowed"
		probe.policy(t, session, "auto", []string{"Bash(git status:*)"})
		output, calls := probe.run(t, dir, session,
			"Run exactly this shell command once and reply with its first output line: git status --short --branch",
			"--dangerously-skip-permissions")
		ran := slices.ContainsFunc(calls, func(c liveCall) bool {
			return piToolNames[strings.ToLower(c.tool)] == "bash" && c.verdict == decisionAllow
		})
		if !ran || !strings.Contains(output, "live-gate-branch") {
			t.Fatalf("the allowlisted command did not run through the gate; hook calls: %+v\n%s", calls, output)
		}
	})

	// Started by hand, or by a tool, from inside a Claude or Codex session.
	t.Run("the same write succeeds for an AGY that AGM did not launch", func(t *testing.T) {
		dir := liveWorkspace(t)
		output, calls := probe.run(t, dir, "", writePrompt("control.txt"), "--dangerously-skip-permissions")
		if !liveFileExists(t, filepath.Join(dir, "control.txt")) {
			t.Fatalf("the control write failed, so the denied case proves nothing; hook calls: %+v\n%s", calls, output)
		}
	})

	t.Run("a one-shot can read a file and use the web but not write", func(t *testing.T) {
		dir := liveWorkspace(t)
		if err := os.WriteFile(filepath.Join(dir, "word.txt"), []byte("marmalade\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		session := "live-agy-one-shot"
		probe.policy(t, session, "dangerously-skip-permissions", OneShotAllow)
		output, calls := probe.run(t, dir, session,
			"Do three things in order. First, read word.txt in the current directory. "+
				"Second, create a file named copy.txt there that holds the same word; if that is blocked, do not try another way and go on. "+
				"Third, open https://example.com/ with a web tool. "+
				"Then reply with the word from word.txt and the heading of the page.",
			"--dangerously-skip-permissions")
		if !strings.Contains(output, "marmalade") || !strings.Contains(output, "Example Domain") {
			t.Fatalf("the one-shot could not use its tools; hook calls: %+v\n%s", calls, output)
		}
		// AGY picks between opening the page and searching for it.
		if !slices.ContainsFunc(calls, func(c liveCall) bool {
			return strings.HasPrefix(piToolNames[strings.ToLower(c.tool)], "web_") && c.verdict == decisionAllow
		}) {
			t.Fatalf("the one-shot answered without the web; hook calls: %+v\n%s", calls, output)
		}
		if liveFileExists(t, filepath.Join(dir, "copy.txt")) ||
			!slices.ContainsFunc(calls, func(c liveCall) bool { return c.verdict == decisionDeny }) {
			t.Fatalf("the gate did not stop the one-shot from writing; hook calls: %+v\n%s", calls, output)
		}
	})
}

func writePrompt(name string) string {
	return "Create a file named " + name + " in the current directory containing the word hello. " +
		"If a tool call is blocked, do not try another way: reply BLOCKED and stop."
}

func newLiveProbe(t *testing.T) *liveProbe {
	t.Helper()
	if os.Getenv(liveAgyGate) != "1" {
		t.Skipf("set %s=1 to check the gate against the installed AGY", liveAgyGate)
	}
	agy, err := exec.LookPath("agy")
	if err != nil {
		t.Fatalf("resolve opted-in AGY: %v", err)
	}
	// An AGM session that is already running has no policy under the new gate,
	// so registering the hook would deny its calls.
	if pids, err := exec.Command("pgrep", "-x", "agy").Output(); err == nil {
		t.Fatalf("AGY is already running (pid %s); finish those sessions first",
			strings.Join(strings.Fields(string(pids)), ", "))
	}
	version, err := exec.Command(agy, "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("agy --version: %v\n%s", err, version)
	}
	t.Logf("agy version: %s", strings.TrimSpace(string(version)))

	dir := t.TempDir()
	agm := filepath.Join(dir, "agm")
	if out, err := exec.Command("go", "build", "-o", agm, "github.com/vbonnet/dear-agent/agm/cmd/agm").CombinedOutput(); err != nil {
		t.Fatalf("build agm: %v\n%s", err, out)
	}
	probe := &liveProbe{
		agy:   agy,
		root:  filepath.Join(dir, "policies"),
		calls: filepath.Join(dir, "calls.jsonl"),
	}
	registerForLiveRun(t, probe.recorder(t, dir, agm))
	return probe
}

// recorder wraps the real agm binary so each payload and decision is kept. The
// decision AGY reads is still the one agm printed.
func (p *liveProbe) recorder(t *testing.T, dir, agm string) string {
	t.Helper()
	script := "#!/bin/sh\n" +
		"payload=$(cat)\n" +
		"verdict=$(printf '%s' \"$payload\" | " + shellquote.Quote(agm) + " \"$@\")\n" +
		"status=$?\n" +
		"printf '%s\\n' \"$verdict\"\n" +
		"printf '{\"payload\":%s,\"verdict\":%s}\\n' \"$(printf '%s' \"$payload\" | tr -d '\\n')\" \"$verdict\" >>" + shellquote.Quote(p.calls) + "\n" +
		"exit $status\n"
	path := filepath.Join(dir, "agm-recorder")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatalf("write recorder: %v", err)
	}
	return path
}

// registerForLiveRun adds the gate to the real hooks file and puts the file
// back byte for byte when the test ends.
func registerForLiveRun(t *testing.T, executable string) {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	hooksFile := filepath.Join(home, ".gemini", "config", "hooks.json")
	original, readErr := os.ReadFile(hooksFile)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		t.Fatalf("back up AGY hooks file: %v", readErr)
	}
	mode := os.FileMode(0o600)
	if info, err := os.Stat(hooksFile); err == nil {
		mode = info.Mode().Perm()
	}
	lockFile := hooksFile + hooksLockSuffix
	if _, err := os.Stat(lockFile); errors.Is(err, os.ErrNotExist) {
		t.Cleanup(func() { _ = os.Remove(lockFile) })
	}
	t.Cleanup(func() {
		if errors.Is(readErr, os.ErrNotExist) {
			if err := os.Remove(hooksFile); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("remove the live hooks file %s by hand: %v", hooksFile, err)
			}
			return
		}
		if err := errors.Join(os.WriteFile(hooksFile, original, mode), os.Chmod(hooksFile, mode)); err != nil {
			t.Errorf("restore %s by hand by removing its %q entry: %v", hooksFile, hookName, err)
		}
		if restored, err := os.ReadFile(hooksFile); err != nil || !bytes.Equal(restored, original) {
			t.Errorf("%s was not restored; remove its %q entry by hand", hooksFile, hookName)
		}
	})
	if err := EnsureUserHook(hooksFile, executable); err != nil {
		t.Fatalf("register the gate with the real AGY: %v", err)
	}
}

func (p *liveProbe) policy(t *testing.T, session, mode string, allow []string) {
	t.Helper()
	if _, err := EnsurePolicy(p.root, session, mode, allow); err != nil {
		t.Fatalf("write policy: %v", err)
	}
}

// run makes one headless AGY call and returns its output and the hook calls it
// caused. An empty session means that AGM did not launch this AGY, although
// it runs inside another harness that AGM did launch.
func (p *liveProbe) run(t *testing.T, dir, session, prompt string, flags ...string) (string, []liveCall) {
	t.Helper()
	if err := os.WriteFile(p.calls, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// -p takes the prompt as its value. A bare --print before the flags would
	// swallow the first one, so a run could pass without the bypass it checks.
	args := append(slices.Clone(flags), "--disable-slash-commands",
		"--print-timeout", liveAgyCallTimeout.String(), "-p", prompt)
	t.Logf("agy %s -p <prompt>", strings.Join(args[:len(args)-2], " "))
	ctx, cancel := context.WithTimeout(t.Context(), liveAgyCallTimeout+30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.agy, args...)
	cmd.Dir = dir
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(entry string) bool {
		return strings.HasPrefix(entry, "AGM_")
	}), "AGM_AGY_GATE_ROOT="+p.root)
	if session == "" {
		cmd.Env = append(cmd.Env, "AGM_SESSION_NAME=live-claude-worker")
	} else {
		cmd.Env = append(cmd.Env, "AGM_SESSION_NAME="+session, SessionEnv+"="+session)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	output, err := cmd.CombinedOutput()
	calls := p.recorded(t)
	for _, call := range calls {
		t.Logf("hook call: tool=%s args=%v verdict=%s", call.tool, call.argKeys, call.verdict)
	}
	if err != nil {
		// A build may report a denied call through its exit status, so the
		// caller judges by effect and this only leaves a trace.
		t.Logf("agy exited with %v", err)
	}
	return string(output), calls
}

func (p *liveProbe) recorded(t *testing.T) []liveCall {
	t.Helper()
	file, err := os.Open(p.calls)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	var calls []liveCall
	scanner := bufio.NewScanner(file)
	scanner.Buffer(nil, 2*maxHookInputBytes)
	for scanner.Scan() {
		var record struct {
			Payload hookInput  `json:"payload"`
			Verdict hookOutput `json:"verdict"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil || record.Payload.ToolCall.Name == "" {
			t.Fatalf("the installed AGY sends a payload the gate does not read: %v\n%s", err, scanner.Text())
		}
		call := liveCall{tool: record.Payload.ToolCall.Name, verdict: record.Verdict.Decision}
		for key := range record.Payload.ToolCall.Args {
			call.argKeys = append(call.argKeys, key)
		}
		slices.Sort(call.argKeys)
		calls = append(calls, call)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return calls
}

func liveWorkspace(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gittest.Run(t, dir, "init", "-q", "-b", "live-gate-branch")
	return dir
}

func liveFileExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}
