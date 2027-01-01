package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

func TestAutoMessage(t *testing.T) {
	tests := []struct {
		name  string
		files []string
		want  string
	}{
		{"single", []string{"dot_gitconfig"}, "chezmoi-deploy: update dot_gitconfig"},
		{"three", []string{"a", "b", "c"}, "chezmoi-deploy: update a, b, c"},
		{"overflow", []string{"a", "b", "c", "d", "e"}, "chezmoi-deploy: update a, b, c and 2 more"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := autoMessage(tt.files); got != tt.want {
				t.Errorf("autoMessage(%v) = %q, want %q", tt.files, got, tt.want)
			}
		})
	}
}

func TestNonEmptyLines(t *testing.T) {
	got := nonEmptyLines("a\n\n  b  \n\nc\n")
	want := []string{"a", "b", "c"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("nonEmptyLines = %v, want %v", got, want)
	}
	if n := len(nonEmptyLines("\n  \n")); n != 0 {
		t.Errorf("nonEmptyLines(blank) len = %d, want 0", n)
	}
}

// run must reject force-push flags before touching chezmoi or git.
func TestRunRejectsForce(t *testing.T) {
	for _, flag := range []string{"--force", "-f", "--force-with-lease"} {
		err := run([]string{flag})
		if err == nil || !strings.Contains(err.Error(), "safe pushes") {
			t.Errorf("run(%q) = %v, want safe-push refusal", flag, err)
		}
	}
}

func TestRunRejectsBadFlags(t *testing.T) {
	if err := run([]string{"-m"}); err == nil || !strings.Contains(err.Error(), "requires a commit message") {
		t.Errorf("run(-m) = %v, want missing-message error", err)
	}
	if err := run([]string{"--bogus"}); err == nil || !strings.Contains(err.Error(), "unknown flag") {
		t.Errorf("run(--bogus) = %v, want unknown-flag error", err)
	}
}

func TestRun_SourceCheckout(t *testing.T) {
	// gittest isolates its own commands, but run inherits the test process
	// environment. Git distinguishes an unset path from an empty one.
	checkoutVars := []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR"}
	for _, key := range checkoutVars {
		t.Setenv(key, "") // Restore the original value or absence at cleanup.
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	repo := gittest.InitRepo(t, filepath.Join(t.TempDir(), "source "))
	caller := gittest.NewRepo(t)
	t.Chdir(caller)
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TRACE", filepath.Join(bin, "calls"))
	const script = `#!/bin/sh
if [ "$1" = source-path ]; then echo "$SOURCE"; exit 0; fi
echo "$*" >> "$TRACE"
exit "$RESULT"
`
	for _, name := range []string{"chezmoi", "gh"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile("caller-only", []byte("unrelated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "draft"), []byte("notes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repo, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RESULT", "1") // Stop at apply if a bad checkout slips through.
	requireRefusal := func(t *testing.T, cause string) {
		t.Helper()
		if err := run(nil); err == nil || !strings.Contains(err.Error(), cause) {
			t.Errorf("run() = %v, want refusal mentioning %q", err, cause)
		}
	}
	t.Setenv("SOURCE", "")
	requireRefusal(t, "absolute chezmoi source path")
	t.Setenv("SOURCE", filepath.Join(repo, "nested"))
	requireRefusal(t, "checkout root")
	t.Setenv("SOURCE", repo)
	for _, key := range checkoutVars {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, filepath.Join(bin, "redirect"))
			requireRefusal(t, "with "+key+" set")
			t.Setenv(key, "")
			requireRefusal(t, "with "+key+" set")
		})
	}
	t.Setenv("RESULT", "0")
	t.Run("preview source changes only", func(t *testing.T) {
		output, err := os.CreateTemp(t.TempDir(), "preview")
		if err != nil {
			t.Fatal(err)
		}
		stdout := os.Stdout
		os.Stdout = output
		t.Cleanup(func() {
			os.Stdout = stdout
			_ = output.Close()
		})
		if err := run([]string{"--dry-run", "one"}); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(output.Name())
		if err != nil || !strings.Contains(string(got), "?? draft\n") || strings.Contains(string(got), "?? caller-only\n") {
			t.Errorf("preview should list only the source change: %q, %v", got, err)
		}
	})
	t.Setenv("RESULT", "1")
	if err := run([]string{"one"}); err == nil || !strings.Contains(err.Error(), "apply failed") {
		t.Fatalf("lost apply failure: %v", err)
	}
	if got := gittest.Run(t, repo, "status", "--porcelain"); got != "?? draft\n" {
		t.Fatalf("premature staging or commit: %q", got)
	}
	t.Setenv("RESULT", "0")
	err := run([]string{"two"})
	if got := gittest.Run(t, caller, "status", "--porcelain"); got != "?? caller-only\n" {
		t.Errorf("changed caller checkout: %q", got)
	}
	if err == nil || !strings.Contains(err.Error(), "safe-push") {
		t.Fatalf("expected push failure with recovery instructions: %v", err)
	}
	if got := gittest.Run(t, repo, "show", "HEAD:draft"); got != "notes" {
		t.Fatalf("lost local commit: %q", got)
	}
	if calls, err := os.ReadFile(os.Getenv("TRACE")); err != nil || string(calls) != "diff one\napply --verbose one\napply --verbose two\n" {
		t.Fatalf("unexpected calls: %q, %v", calls, err)
	}
}
