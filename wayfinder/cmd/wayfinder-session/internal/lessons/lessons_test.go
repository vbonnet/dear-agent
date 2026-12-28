package lessons

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeArchive(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func paths(r Report) []string {
	out := make([]string, len(r.Matches))
	for i, m := range r.Matches {
		out[i] = filepath.ToSlash(m.Path)
	}
	return out
}

func TestSearchRanksByDistinctTerms(t *testing.T) {
	root := writeArchive(t, map[string]string{
		"wf/a/RETRO-a.md":             "Rebase, rebase.\nRebase again.\n",
		"wf/b/RETRO-b.md":             "The merge loop did a Rebase.\n",
		"retrospectives/2026-ci.md":   "rebase\n",
		"wf/c/RETRO-unrelated.md":     "nothing here\n",
		"wf/c/RESEARCH-solutions.md":  "rebase in the merge loop, but not a retrospective\n",
		"wf/c/retro-notes.txt":        "rebase, but not Markdown\n",
		".git/RETRO-internal.md":      "rebase\n",
		"node_modules/x/RETRO-dep.md": "rebase\n",
	})
	report, err := Search(root, []string{"rebase", "Merge Loop", " ", "REBASE"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"wf/b/RETRO-b.md", "wf/a/RETRO-a.md", "retrospectives/2026-ci.md"}
	if got := paths(report); !slices.Equal(got, want) {
		t.Errorf("matches = %v, want %v", got, want)
	}
	if report.Searched != 4 || report.Unreadable != 0 {
		t.Errorf("searched %d (unreadable %d), want 4 (0)", report.Searched, report.Unreadable)
	}
	if got := report.Matches[0].Terms; !slices.Equal(got, []string{"rebase", "merge loop"}) {
		t.Errorf("terms = %v", got)
	}
}

func TestSearchCountsIdenticalCopiesOnce(t *testing.T) {
	root := writeArchive(t, map[string]string{
		"wf/a/RETRO-a.md":           "a stale lock\n",
		"worktrees/wf/a/RETRO-a.md": "a stale lock\n",
	})
	report, err := Search(root, []string{"stale"})
	if err != nil {
		t.Fatal(err)
	}
	if report.Searched != 1 || len(report.Matches) != 1 {
		t.Errorf("searched %d, matched %d, want 1 and 1", report.Searched, len(report.Matches))
	}
}

func TestSearchExcerptsBestLinesInFileOrder(t *testing.T) {
	long := "lock " + strings.Repeat("é", 300)
	root := writeArchive(t, map[string]string{
		"RETRO-a.md": "lock one\n" + long + "\nlock two\n- the stale lock\nlock three\n",
	})
	report, err := Search(root, []string{"stale", "lock"})
	if err != nil {
		t.Fatal(err)
	}
	got := report.Matches[0].Excerpts
	if len(got) != 3 || got[0] != "lock one" || got[2] != "- the stale lock" {
		t.Fatalf("excerpts = %q", got)
	}
	if n := len([]rune(got[1])); n != maxExcerptRunes+len("...") {
		t.Errorf("long line kept %d runes", n)
	}
}

func TestSearchReportsWhatItCouldNotRead(t *testing.T) {
	root := writeArchive(t, map[string]string{"RETRO-a.md": "stale\n", "RETRO-big.md": ""})
	if err := os.Truncate(filepath.Join(root, "RETRO-big.md"), maxFileBytes+1); err != nil {
		t.Fatal(err)
	}
	report, err := Search(root, []string{"stale"})
	if err != nil {
		t.Fatal(err)
	}
	if report.Unreadable != 1 || report.Searched != 1 {
		t.Errorf("unreadable %d, searched %d, want 1 and 1", report.Unreadable, report.Searched)
	}
}

func TestSearchHandlesArchiveEntryPoints(t *testing.T) {
	root := writeArchive(t, map[string]string{"retrospectives/nested/decision.md": "retry later"})
	dir := filepath.Join(root, "retrospectives")
	link := filepath.Join(root, "archive-link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []string{dir, link} {
		report, err := Search(entry, []string{"retry"})
		if err != nil || report.Searched != 1 || len(report.Matches) != 1 || report.Matches[0].Path != filepath.Join("nested", "decision.md") {
			t.Errorf("search %q lost a retrospective: %+v, %v", entry, report, err)
		}
	}
}

func TestSearchIgnoresDirectoriesAboveSelectedRoot(t *testing.T) {
	archive := writeArchive(t, map[string]string{
		"retrospectives/project/README.md":         "retry",
		"retrospectives/project/RETRO-decision.md": "retry later",
	})
	report, err := Search(filepath.Join(archive, "retrospectives", "project"), []string{"retry"})
	if err != nil || report.Searched != 1 || !slices.Equal(paths(report), []string{"RETRO-decision.md"}) {
		t.Errorf("archive location changed which files count: %+v, %v", report, err)
	}
}

func TestSearchShowsLateMatchOnLongLine(t *testing.T) {
	root := writeArchive(t, map[string]string{"RETRO-a.md": strings.Repeat("é", 240) + " retry later"})
	report, err := Search(root, []string{"RETRY"})
	if err != nil || len(report.Matches) != 1 || len(report.Matches[0].Excerpts) != 1 {
		t.Fatalf("search: %+v, %v", report, err)
	}
	excerpt := report.Matches[0].Excerpts[0]
	if !strings.Contains(excerpt, "retry") || len([]rune(excerpt)) > maxExcerptRunes+6 {
		t.Errorf("expected a bounded excerpt showing the matching term, got %q", excerpt)
	}
}

func TestSearchCountsUnreadableChildAndContinues(t *testing.T) {
	root := writeArchive(t, map[string]string{"RETRO-a.md": "retry", "hidden/RETRO-b.md": "retry later"})
	dir := filepath.Join(root, "hidden")
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("runner can read directories without permission")
	}
	report, err := Search(root, []string{"retry"})
	if err != nil || report.Unreadable != 1 || report.Searched != 1 || len(report.Matches) != 1 {
		t.Errorf("expected partial coverage with one match, got %+v, %v", report, err)
	}
}

func TestSearchRejectsUnreadableRoot(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := os.ReadDir(dir); err == nil {
		t.Skip("runner can read directories without permission")
	}
	if _, err := Search(dir, []string{"retry"}); err == nil {
		t.Error("unreadable root reported a successful empty search")
	}
}

func TestSearchRejectsBadInput(t *testing.T) {
	root := writeArchive(t, map[string]string{"RETRO-a.md": "stale\n"})
	cases := map[string]struct {
		root  string
		terms []string
	}{
		"blank terms":  {root, []string{" ", ""}},
		"missing root": {filepath.Join(root, "absent"), []string{"stale"}},
		"file as root": {filepath.Join(root, "RETRO-a.md"), []string{"stale"}},
	}
	for name, tc := range cases {
		if _, err := Search(tc.root, tc.terms); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}
