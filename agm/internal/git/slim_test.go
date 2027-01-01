package git

import (
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := gittest.Command(t, dir, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func writeIn(t *testing.T, root, name, content string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// filesIn maps every file of a worktree to its content.
func filesIn(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := os.ReadFile(path)
		name, _ := filepath.Rel(root, path)
		files[name] = string(content)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	delete(files, ".git")
	return files
}

// slimRepo returns a worktree with a folder in every state that git tells apart.
func slimRepo(t *testing.T) (repo, wt string) {
	t.Helper()
	dir := t.TempDir()
	repo, wt = filepath.Join(dir, "repo"), filepath.Join(dir, "wt")
	initTestRepo(t, repo)
	for name, content := range map[string]string{
		"AGENTS.md": "how to work here\n", ".gitignore": ".env\n.terraform/\n",
		"src/main.go": "package main\n", "src/deep/er/util.go": "package er\n",
		"src/edited.go": "one\n", "src/quiet.go": "one\n", "src/both.go": "one\n",
		"src/gone.go": "staged deletion\n",
	} {
		writeIn(t, repo, name, content)
	}
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "commit", "-m", "files")
	gitIn(t, repo, "worktree", "add", "-b", "feature", wt)

	writeIn(t, wt, "src/only-here.go", "committed\n")
	gitIn(t, wt, "add", "-A")
	gitIn(t, wt, "commit", "-m", "a commit that nobody pushed")
	writeIn(t, wt, "src/edited.go", "two\n")
	writeIn(t, wt, "src/deep/note.md", "untracked\n")
	writeIn(t, wt, "src/deep/er/.env", "ignored, beside tracked files\n")
	writeIn(t, wt, "infra/.terraform/state", "ignored folder\n")
	writeIn(t, wt, "src/staged.go", "staged\n")
	writeIn(t, wt, "src/both.go", "staged\n")
	gitIn(t, wt, "add", "src/staged.go", "src/both.go")
	writeIn(t, wt, "src/both.go", "and edited again\n")
	gitIn(t, wt, "update-index", "--assume-unchanged", "src/quiet.go")
	writeIn(t, wt, "src/quiet.go", "an edit that git status hides\n")
	gitIn(t, wt, "rm", "--quiet", "src/gone.go")
	return repo, wt
}

// What git can't bring back has to be on the disk afterwards, and what it can
// has to come back.
func TestSlimWorktree_LosesNothing(t *testing.T) {
	repo, wt := slimRepo(t)
	before := filesIn(t, wt)
	status := gitIn(t, wt, "status", "--porcelain", "--ignored", "--untracked-files=all")

	if can, err := CanSlim(wt); err != nil || !can {
		t.Fatalf("CanSlim = %v, %v", can, err)
	}
	if err := SlimWorktree(wt); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, name := range []string{
		"README.md", "AGENTS.md", ".gitignore", // the top folder
		"src/edited.go", "src/both.go", "src/quiet.go", "src/deep/note.md", // work
		"src/deep/er/.env", "infra/.terraform/state", // ignored
	} {
		want[name] = before[name]
	}
	if got := filesIn(t, wt); !maps.Equal(got, want) {
		t.Errorf("files on disk after slimming:\n%v\nwant:\n%v", got, want)
	}
	if got := gitIn(t, wt, "status", "--porcelain", "--ignored", "--untracked-files=all"); got != status {
		t.Errorf("git status changed from\n%s\nto\n%s", status, got)
	}
	if sparse, err := IsSparse(wt); err != nil || !sparse {
		t.Errorf("IsSparse = %v, %v after slimming", sparse, err)
	}
	if can, err := CanSlim(wt); err != nil || can {
		t.Errorf("CanSlim = %v, %v for a worktree that is slim already", can, err)
	}
	if sparse, err := IsSparse(repo); err != nil || sparse {
		t.Errorf("IsSparse = %v, %v for the main checkout", sparse, err)
	}

	gitIn(t, wt, "sparse-checkout", "disable")
	if got := filesIn(t, wt); !maps.Equal(got, before) {
		t.Errorf("files after `git sparse-checkout disable`:\n%v\nwant:\n%v", got, before)
	}
}

// Git would bring the file back with the others, and the deletion would be lost.
func TestCanSlim_NotWithADeletionThatIsNotStaged(t *testing.T) {
	_, wt := slimRepo(t)
	if err := os.Remove(filepath.Join(wt, "src/main.go")); err != nil {
		t.Fatal(err)
	}
	if can, err := CanSlim(wt); err != nil || can {
		t.Errorf("CanSlim = %v, %v, want false", can, err)
	}
	if _, err := CanSlim(t.TempDir()); err == nil {
		t.Error("CanSlim outside any repository reports no error")
	}
}

// A hook of another repository starts the sweep, with that repository in its
// environment.
func TestSlimWorktree_WorksOnTheGivenWorktree(t *testing.T) {
	repo, wt := slimRepo(t)
	hook := t.TempDir()
	initTestRepo(t, hook)
	t.Setenv("GIT_DIR", filepath.Join(hook, ".git"))
	t.Setenv("GIT_WORK_TREE", hook)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(hook, ".git", "index"))

	if edited, err := LastEdit(wt); err != nil || edited.IsZero() {
		t.Errorf("LastEdit = %v, %v", edited, err)
	}
	if err := SlimWorktree(wt); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]bool{wt: true, repo: false, hook: false} {
		if sparse, err := IsSparse(dir); err != nil || sparse != want {
			t.Errorf("IsSparse(%s) = %v, %v, want %v", dir, sparse, err, want)
		}
	}
}

func TestLastEdit(t *testing.T) {
	repo := t.TempDir()
	initTestRepo(t, repo)
	commitFile(t, repo, "tracked.txt", "one\n", "tracked")
	if edited, err := LastEdit(repo); err != nil || !edited.IsZero() {
		t.Errorf("clean worktree: %v, %v, want no edit", edited, err)
	}

	old, recent := time.Now().Add(-72*time.Hour), time.Now().Add(-time.Hour).Truncate(time.Second)
	writeIn(t, repo, "tracked.txt", "two\n")
	writeIn(t, repo, "docs/a name with spaces", "new\n")
	for name, when := range map[string]time.Time{"tracked.txt": old, "docs/a name with spaces": recent} {
		if err := os.Chtimes(filepath.Join(repo, name), when, when); err != nil {
			t.Fatal(err)
		}
	}
	index := filepath.Join(repo, ".git", "index")
	before, err := os.Stat(index)
	if err != nil {
		t.Fatal(err)
	}
	if edited, err := LastEdit(repo); err != nil || !edited.Equal(recent) {
		t.Errorf("newest edit = %v, %v, want %v", edited, err, recent)
	}
	if after, err := os.Stat(index); err != nil || !after.ModTime().Equal(before.ModTime()) || !os.SameFile(before, after) {
		t.Errorf("looking for edits rewrote the index: %v", err)
	}
	if _, err := LastEdit(t.TempDir()); err == nil {
		t.Error("a folder outside any repository has no last edit to report")
	}
}
