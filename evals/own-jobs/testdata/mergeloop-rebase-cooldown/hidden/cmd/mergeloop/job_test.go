package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestJobCooldownFlag(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "mergeloop")
	if output, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	cmd := exec.Command(binary, "tick", "-h")
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
	help, _ := cmd.CombinedOutput() // asking for help may exit non-zero
	_, after, found := strings.Cut(string(help), "-rebase-cooldown")
	if !found {
		t.Fatalf("no --rebase-cooldown flag in:\n%s", help)
	}
	if text, _, _ := strings.Cut(after, "\n  -"); !strings.Contains(text, "30m") {
		t.Errorf("the flag's help does not show a default of 30 minutes: %s", text)
	}
}
