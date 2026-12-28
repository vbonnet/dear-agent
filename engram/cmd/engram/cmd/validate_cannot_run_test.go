package cmd

import (
	"encoding/json"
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

	checkUnreadableFile(t, env.bin, dir, "gone.yaml", ValidatorYAMLTokenCounter)
	checkUnreadableFile(t, env.bin, t.TempDir(), "gone.ai.md", ValidatorLinkChecker)
}

func checkUnreadableFile(t *testing.T, bin, dir, name string, kind ValidatorType) {
	t.Helper()
	unreadable := filepath.Join(dir, name)
	if err := os.Symlink(filepath.Join(dir, "missing"), unreadable); err != nil {
		t.Fatal(err)
	}
	// Compare the diagnostic with the underlying filesystem error on this OS.
	_, err := os.ReadFile(unreadable)
	var readErr *os.PathError
	if !errors.As(err, &readErr) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected a broken link, got %v", err)
	}
	cause := readErr.Err.Error()
	for _, flags := range [][]string{nil, {"--json"}} {
		// The CLI writes its version banner to stderr. A JSON consumer
		// must be able to decode stdout without stripping any prefix.
		args := append([]string{"validate"}, flags...)
		if kind == ValidatorLinkChecker {
			args = append(args, "--type", "linkchecker")
		}
		data, err := exec.CommandContext(t.Context(), bin, append(args, dir)...).Output()
		output := string(data)
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
			t.Errorf("%v: want exit 1 for an unreadable file, got %v\n%s", flags, err, output)
		}
		if len(flags) == 0 {
			wants := []string{unreadable + " (" + string(kind) + ")", "validator_failed", cause, "Errors: 1\n"}
			if kind == ValidatorYAMLTokenCounter {
				wants = append(wants, "plain.yaml", "marker.yaml", "[no_frontmatter]", "Warnings: 2\n")
			}
			for _, want := range wants {
				if !strings.Contains(output, want) {
					t.Errorf("text output lacks %q\n%s", want, output)
				}
			}
			continue
		}
		checkValidationReport(t, output, unreadable, cause, kind)
	}
}

func checkValidationReport(t *testing.T, output, unreadable, cause string, kind ValidatorType) {
	t.Helper()
	var report ValidationSummary
	if err := json.Unmarshal([]byte(output), &report); err != nil {
		t.Fatalf("invalid validation JSON: %v\n%s", err, output)
	}
	expected := []string{filepath.Base(unreadable)}
	if kind == ValidatorYAMLTokenCounter {
		expected = append(expected, "marker.yaml", "plain.yaml")
	}
	if report.TotalFiles != len(expected) || report.FilesValidated != len(expected)-1 || report.ErrorCount != 1 || report.WarningCount != len(expected)-1 || len(report.Results) != len(expected) {
		t.Errorf("unexpected validation totals: %+v", report)
	}
	seen := make(map[string]bool)
	for _, r := range report.Results {
		if seen[r.FilePath] || r.ValidatorType != kind {
			t.Errorf("duplicate or misclassified result: %+v", r)
		}
		seen[r.FilePath] = true
		if r.FilePath == unreadable {
			if len(r.Errors) != 1 || r.Errors[0].FilePath != unreadable || r.Errors[0].Type != "validator_failed" || !strings.Contains(r.Errors[0].Message, cause) {
				t.Errorf("missing file or read failure: %+v", r)
			}
		} else if len(r.Errors) != 0 || len(r.Warnings) != 1 || r.Warnings[0].Type != "no_frontmatter" {
			t.Errorf("expected one frontmatter warning: %+v", r)
		}
	}
	for _, name := range expected {
		if !seen[filepath.Join(filepath.Dir(unreadable), name)] {
			t.Errorf("missing result for %s", name)
		}
	}
}
