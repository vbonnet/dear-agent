package cmd

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestIntegration_ValidatorCannotRun checks that a file no validator could
// read fails the run, while plain YAML with nothing to count does not.
func TestIntegration_ValidatorCannotRun(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping integration test in short mode")
	}
	env := setupValidateTest(t)
	dir := t.TempDir()
	for name, content := range map[string]string{
		"plain.yaml":  "key: value\n",
		"marker.yaml": "---\nkey: value\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	output, err := runValidateCommand(t, env.bin, dir)
	if err != nil || !strings.Contains(output, "Errors: 0\n") || !strings.Contains(output, "Warnings: 2\n") {
		t.Fatalf("plain YAML: want exit 0 with two warnings, got %v\n%s", err, output)
	}

	unreadable := filepath.Join(dir, "gone.yaml")
	if err := os.Symlink(filepath.Join(dir, "missing"), unreadable); err != nil {
		t.Fatal(err)
	}
	for _, flags := range [][]string{nil, {"--json"}} {
		output, err := runValidateCommand(t, env.bin, append(flags, dir)...)
		exitErr := &exec.ExitError{}
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			t.Errorf("%v: want exit 1 for an unreadable file, got %v\n%s", flags, err, output)
		}
		for _, want := range []string{unreadable, "validator_failed", "plain.yaml"} {
			if !strings.Contains(output, want) {
				t.Errorf("%v: output lacks %q\n%s", flags, want, output)
			}
		}
	}
}
