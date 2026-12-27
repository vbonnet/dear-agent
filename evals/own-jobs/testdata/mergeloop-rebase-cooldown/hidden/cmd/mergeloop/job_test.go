package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// jobCommand builds the command and returns a function that runs it as a
// process of its own, as in production. Its gh lists one pull request that is
// behind main, and its safe-rebase only notes that it was called.
func jobCommand(t *testing.T) (run func(args ...string) (output string, rebases int, err error)) {
	t.Helper()
	dir := t.TempDir()
	binary, tools, calls := filepath.Join(dir, "mergeloop"), filepath.Join(dir, "tools"), filepath.Join(dir, "calls")
	if output, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if err := os.Mkdir(tools, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string]string{
		"gh": `[ "$1 $2" = "pr list" ] || exit 1
echo '[{"number": 7, "mergeable": "MERGEABLE", "mergeStateStatus": "BEHIND"}]'`,
		"safe-rebase": `echo "$@" >> '` + calls + `'`,
	} {
		if err := os.WriteFile(filepath.Join(tools, name), []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return func(args ...string) (string, int, error) {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Env = append(os.Environ(), "HOME="+dir, "DEAR_AGENT_STATE_DIR="+filepath.Join(dir, "state"),
			"PATH="+tools+string(os.PathListSeparator)+os.Getenv("PATH"))
		output, runErr := cmd.CombinedOutput()
		noted, err := os.ReadFile(calls)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return string(output), strings.Count(string(noted), "\n"), runErr
	}
}

func TestJobCooldownFlag(t *testing.T) {
	run := jobCommand(t)
	help, _, _ := run("tick", "-h") // which exits with 1
	_, after, found := strings.Cut(help, "-rebase-cooldown")
	if !found {
		t.Fatalf("no --rebase-cooldown flag in:\n%s", help)
	}
	if text, _, _ := strings.Cut(after, "\n  -"); !strings.Contains(text, "30m") {
		t.Errorf("the flag's help does not show a default of 30 minutes: %s", text)
	}
	for _, step := range []struct {
		when  string
		flags []string
		want  int
	}{
		{"the first tick", nil, 1},
		{"a tick right after it", nil, 1},
		{"a wait of an hour", []string{"--rebase-cooldown=1h"}, 1},
		{"a wait that is over", []string{"--rebase-cooldown=1ns"}, 2},
		{"no wait", []string{"--rebase-cooldown=0"}, 3},
	} {
		output, rebases, err := run(append([]string{"tick", "--repo", "owner/repo"}, step.flags...)...)
		if err != nil || rebases != step.want {
			t.Fatalf("%s: %d rebases so far, want %d; it ended with %v and printed:\n%s", step.when, rebases, step.want, err, output)
		}
	}
}
