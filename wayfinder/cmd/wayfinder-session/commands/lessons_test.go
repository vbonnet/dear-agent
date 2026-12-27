package commands

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runLessons(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	LessonsCmd.SetOut(&out)
	if err := LessonsCmd.RunE(LessonsCmd, args); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestLessonsCmdRecordsWhatItSearched(t *testing.T) {
	root := t.TempDir()
	for i := range 7 {
		name := filepath.Join(root, fmt.Sprintf("RETRO-%d.md", i))
		if err := os.WriteFile(name, fmt.Appendf(nil, "stale lock %d\n", i), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := runLessons(t, root, "stale", "merge loop")
	for _, want := range []string{
		"Searched: 7 retrospectives under " + root + ` for "stale", "merge loop"; 7 matched`,
		"1. RETRO-0.md (mentions stale)\n   > stale lock 0\n",
		"2 more matched",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "RETRO-5.md") {
		t.Errorf("printed more than the default limit:\n%s", got)
	}
	if got := runLessons(t, root, "absent"); !strings.Contains(got, "; 0 matched") {
		t.Errorf("empty result should still say what was searched:\n%s", got)
	}
}

func TestLessonsCmdReportsIncompleteCoverage(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "RETRO-large.md"), make([]byte, 2<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	got := runLessons(t, root, "missing")
	if !strings.Contains(got, "Not searched: 1") {
		t.Errorf("incomplete archive reported as an empty search: %s", got)
	}
}

func TestLessonsCmdRejectsBadInput(t *testing.T) {
	if err := LessonsCmd.Args(LessonsCmd, []string{t.TempDir()}); err == nil {
		t.Error("expected an argument error without a term")
	}
	lessonsLimit = 0
	t.Cleanup(func() { lessonsLimit = 5 })
	if err := LessonsCmd.RunE(LessonsCmd, []string{t.TempDir(), "stale"}); err == nil {
		t.Error("expected an error for --limit 0")
	}
}
