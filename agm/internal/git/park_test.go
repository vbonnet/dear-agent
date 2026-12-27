package git

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type parkRepo struct {
	t        *testing.T
	repo, wt string
}

func newParkRepo(t *testing.T) parkRepo {
	t.Helper()
	dir := t.TempDir()
	r := parkRepo{t: t, repo: filepath.Join(dir, "repo"), wt: filepath.Join(dir, "wt")}
	initTestRepo(t, r.repo)
	commitFile(t, r.repo, "tracked.txt", "one\n", "tracked")
	commitFile(t, r.repo, "gone.txt", "bye\n", "gone")
	if err := os.Mkdir(filepath.Join(r.repo, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	commitFile(t, r.repo, "docs/kept.md", "kept\n", "docs")
	commitFile(t, r.repo, ".gitignore", "*.log\n.env*\nnode_modules/\n*.pem\n", "ignore")
	r.git(r.repo, "worktree", "add", "-b", "feature", r.wt)
	return r
}

func (r parkRepo) git(dir string, args ...string) string {
	r.t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (r parkRepo) write(name, content string) {
	r.t.Helper()
	p := filepath.Join(r.wt, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// The point of parking: remove the folder, make a new one from the ref, and
// have the same files back.
func TestParkWorktree_WorkComesBackAfterTheFolderIsGone(t *testing.T) {
	r := newParkRepo(t)
	r.write("tracked.txt", "two\n")
	r.write("new/deep/notes.md", "notes\n")
	r.write("staged.txt", "staged\n")
	r.git(r.wt, "add", "staged.txt")
	if err := os.Remove(filepath.Join(r.wt, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	r.write("build.log", "noise")
	before := r.git(r.wt, "status", "--porcelain")

	ref, err := ParkWorktree(r.wt, "fix/odd name")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ref, ParkedRefPrefix+"fix-odd-name-") {
		t.Errorf("ref = %q", ref)
	}
	if after := r.git(r.wt, "status", "--porcelain"); after != before {
		t.Errorf("parking changed the worktree:\nbefore\n%s\nafter\n%s", before, after)
	}
	if msg := r.git(r.repo, "log", "-1", "--format=%B", ref); !strings.Contains(msg, "build.log") {
		t.Errorf("the message does not name the ignored file that was left out:\n%s", msg)
	}

	if err := RemoveWorktree(r.repo, r.wt, true); err != nil {
		t.Fatal(err)
	}
	back := filepath.Join(filepath.Dir(r.wt), "back")
	r.git(r.repo, "worktree", "add", "--detach", back, ref)
	for name, want := range map[string]string{
		"tracked.txt": "two\n", "new/deep/notes.md": "notes\n", "staged.txt": "staged\n", "docs/kept.md": "kept\n",
	} {
		if got, err := os.ReadFile(filepath.Join(back, name)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(back, "gone.txt")); !os.IsNotExist(err) {
		t.Error("the deletion of gone.txt was not kept")
	}
	if r.git(r.repo, "rev-parse", ref+"^") != r.git(r.repo, "rev-parse", "feature") {
		t.Error("the saved commit does not sit on top of the branch")
	}
}

func TestParkWorktree_SparseCheckoutDoesNotLookLikeDeletions(t *testing.T) {
	r := newParkRepo(t)
	r.git(r.wt, "sparse-checkout", "set", "--no-cone", "/tracked.txt", "/new/")
	r.write("new/a.txt", "a\n")

	ref, err := ParkWorktree(r.wt, "sparse")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.git(r.repo, "diff", "--name-status", "feature", ref); got != "A\tnew/a.txt" {
		t.Errorf("saved changes:\n%s\nwant only the new file", got)
	}
}

func TestParkWorktree_CleanWorktree(t *testing.T) {
	r := newParkRepo(t)
	if ref, err := ParkWorktree(r.wt, "wt"); err != nil || ref != "" {
		t.Errorf("clean on a branch: %q, %v; want nothing to save", ref, err)
	}

	r.git(r.wt, "checkout", "--detach", "main")
	if ref, err := ParkWorktree(r.wt, "wt"); err != nil || ref != "" {
		t.Errorf("detached at main: %q, %v; want nothing to save", ref, err)
	}

	commitFile(t, r.wt, "loose.txt", "x", "on no branch")
	loose := r.git(r.wt, "rev-parse", "HEAD")
	ref, err := ParkWorktree(r.wt, "wt")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.git(r.repo, "rev-parse", ref); got != loose {
		t.Errorf("detached commit: kept %s, want %s", got, loose)
	}
}

func TestParkWorktree_RefusesWhatGitWouldNotSave(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(parkRepo)
		mention string
	}{
		{"settings that git ignores", func(r parkRepo) { r.write("app/.env.local", "A=1") }, ".env.local"},
		{"a key that git ignores", func(r parkRepo) { r.write("server.pem", "x") }, "server.pem"},
		{"a new repository inside", func(r parkRepo) {
			r.git(r.repo, "init", filepath.Join(r.wt, "inner"))
			r.write("inner/work.txt", "x")
		}, "inner"},
		{"another worktree inside", func(r parkRepo) {
			r.git(r.repo, "worktree", "add", "-b", "nested", filepath.Join(r.wt, "nested"))
		}, "nested"},
		{"more than the size limit", func(r parkRepo) {
			f, err := os.Create(filepath.Join(r.wt, "huge.bin"))
			if err != nil {
				r.t.Fatal(err)
			}
			defer func() { _ = f.Close() }()
			if err := f.Truncate(MaxParkedBytes + 1); err != nil {
				r.t.Fatal(err)
			}
		}, "limit"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newParkRepo(t)
			tc.arrange(r)
			if err := CheckParkable(r.wt); !errors.Is(err, ErrCannotPark) || !strings.Contains(err.Error(), tc.mention) {
				t.Errorf("CheckParkable = %v, want a refusal that names %s", err, tc.mention)
			}
			if ref, err := ParkWorktree(r.wt, "wt"); !errors.Is(err, ErrCannotPark) || ref != "" {
				t.Errorf("ParkWorktree = %q, %v; want a refusal", ref, err)
			}
			if refs := r.git(r.repo, "for-each-ref", ParkedRefPrefix); refs != "" {
				t.Errorf("a refusal left refs behind: %s", refs)
			}
		})
	}
}

func TestCheckParkable_AllowsWhatAnInstallBringsBack(t *testing.T) {
	r := newParkRepo(t)
	r.write("node_modules/pkg/test/fixture.pem", "x")
	r.write("node_modules/pkg/.env.example", "x")
	if err := CheckParkable(r.wt); err != nil {
		t.Errorf("CheckParkable = %v, want nil", err)
	}
}

func TestUncommittedActivity(t *testing.T) {
	r := newParkRepo(t)
	if got, err := UncommittedActivity(r.wt); err != nil || !got.IsZero() {
		t.Fatalf("clean worktree: %v, %v; want the zero time", got, err)
	}
	r.write("old.txt", "x")
	r.write("new/recent.txt", "x")
	recent := time.Now().Add(-time.Hour).Truncate(time.Second)
	for name, at := range map[string]time.Time{"old.txt": recent.Add(-48 * time.Hour), "new/recent.txt": recent} {
		if err := os.Chtimes(filepath.Join(r.wt, name), at, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(r.wt, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	if got, err := UncommittedActivity(r.wt); err != nil || !got.Equal(recent) {
		t.Errorf("UncommittedActivity = %v, %v; want %v", got, err, recent)
	}
}
