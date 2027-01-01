package git

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/gittest"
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
	commitFile(t, r.repo, ".gitignore", "*.log\n.env*\nnode_modules/\n*.pem\n*.local\n", "ignore")
	r.git(r.repo, "worktree", "add", "-b", "feature", r.wt)
	return r
}

func (r parkRepo) git(dir string, args ...string) string {
	r.t.Helper()
	out, err := gittest.Command(r.t, dir, args...).CombinedOutput()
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
	r.git(r.wt, "sparse-checkout", "set", "--no-cone", "/tracked.txt", "/.gitignore", "/new/")
	r.write("new/a.txt", "a\n")
	// Git asks for a flag before it adds anything outside the chosen folders.
	r.write("other/b.txt", "b\n")
	r.write("other/settings.local", "ignored\n")

	ref, err := ParkWorktree(r.wt, "sparse")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.git(r.repo, "diff", "--name-status", "feature", ref); got != "A\tnew/a.txt\nA\tother/b.txt\nA\tother/settings.local" {
		t.Errorf("saved changes:\n%s\nwant only the three new files", got)
	}
}

func TestParkDetachedCommitFromHook(t *testing.T) {
	r, other := newParkRepo(t), newParkRepo(t)
	r.git(r.wt, "checkout", "--detach")
	r.write("tracked.txt", "detached change\n")
	r.git(r.wt, "commit", "-am", "detached edit")
	head := r.git(r.wt, "rev-parse", "HEAD")
	t.Setenv("GIT_DIR", filepath.Join(other.repo, ".git"))
	t.Setenv("GIT_WORK_TREE", other.repo)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(other.repo, ".git", "index"))
	ref, err := ParkWorktree(r.wt, "wt")
	if err != nil || ref == "" {
		t.Fatalf("unreferenced detached commit not saved: %q, %v", ref, err)
	}
	if got := r.git(r.repo, "rev-parse", ref); got != head {
		t.Fatalf("kept %s, want %s", got, head)
	}
	if got := other.git(other.repo, "for-each-ref", ParkedRefPrefix); got != "" {
		t.Errorf("other repo got %q", got)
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

func TestParkFileNamedLikeGitlink(t *testing.T) {
	r := newParkRepo(t)
	const name = "quarterly 160000 report"
	r.write(name, "ordinary file\n")
	ref, err := ParkWorktree(r.wt, "wt")
	if err != nil || ref == "" {
		t.Fatalf("regular file not parked: %q, %v", ref, err)
	}
	if got := r.git(r.repo, "show", ref+":"+name); got != "ordinary file" {
		t.Fatalf("saved content %q", got)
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
		}, "201 MiB of uncommitted files is more than the 200 MiB limit"},
		{"an edit hidden by assume-unchanged", func(r parkRepo) {
			r.git(r.wt, "update-index", "--assume-unchanged", "tracked.txt")
			r.write("tracked.txt", "hidden edit\n")
		}, "tracked.txt"},
		{"a deletion hidden by assume-unchanged", func(r parkRepo) {
			r.git(r.wt, "update-index", "--assume-unchanged", "tracked.txt")
			if err := os.Remove(filepath.Join(r.wt, "tracked.txt")); err != nil {
				r.t.Fatal(err)
			}
		}, "tracked.txt"},
		{"an edit hidden by skip-worktree", func(r parkRepo) {
			r.git(r.wt, "update-index", "--skip-worktree", "tracked.txt")
			r.write("tracked.txt", "hidden edit\n")
		}, "tracked.txt"},
		{"a branch without a commit", func(r parkRepo) {
			r.git(r.wt, "checkout", "--orphan", "fresh")
		}, "HEAD"},
		{"a staged link to another repository", func(r parkRepo) {
			head := r.git(r.wt, "rev-parse", "HEAD")
			r.git(r.wt, "update-index", "--add", "--cacheinfo", "160000,"+head+",sub")
		}, "another repository"},
		{"a paused rebase with changes put aside", func(r parkRepo) {
			commitFile(r.t, r.wt, "more.txt", "more\n", "more")
			r.write("tracked.txt", "put aside\n")
			r.git(r.wt, "-c", "sequence.editor=sed -i.bak s/^pick/edit/", "rebase", "-i", "--autostash", "HEAD~1")
			if status := r.git(r.wt, "status", "--porcelain"); status != "" {
				r.t.Fatalf("setup: the worktree should look clean, got %s", status)
			}
		}, "rebase"},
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

// Ignored does not mean unwanted: settings and notes are ignored too.
func TestParkWorktree_SavesIgnoredFilesThatAreNotBuildOutput(t *testing.T) {
	r := newParkRepo(t)
	commitFile(t, r.wt, ".gitignore", "*.local.json\n*.log\n/tool\nnode_modules/\n*odd*\n", "ignore more")
	r.write(".claude/settings.local.json", `{"permissions":{}}`)
	r.write("notes *odd* [1].md", "literal name")
	r.write("tool", "\x7fELF-program")
	r.write("run.log", "noise")
	r.write("node_modules/a/index.js", "x")
	r.write("node_modules/b/index.js", "x")

	ref, err := ParkWorktree(r.wt, "wt")
	if err != nil {
		t.Fatal(err)
	}
	saved := r.git(r.repo, "-c", "core.quotePath=false", "diff", "--name-only", "feature", ref)
	if saved != ".claude/settings.local.json\nnotes *odd* [1].md" {
		t.Errorf("saved:\n%s", saved)
	}
	msg := r.git(r.repo, "log", "-1", "--format=%B", ref)
	for _, dropped := range []string{"  tool", "  run.log", "  node_modules/"} {
		if strings.Count(msg, dropped+"\n")+strings.Count(msg+"\n", dropped+"\n") == 0 {
			t.Errorf("message does not name%s:\n%s", dropped, msg)
		}
	}
	if strings.Contains(msg, "index.js") {
		t.Errorf("a dropped folder is listed file by file:\n%s", msg)
	}
}

func TestParkWorktree_KeepsStagedContentThatTheFileNoLongerHas(t *testing.T) {
	r := newParkRepo(t)
	r.write("tracked.txt", "staged version\n")
	r.git(r.wt, "add", "tracked.txt")
	r.write("tracked.txt", "version on disk\n")

	ref, err := ParkWorktree(r.wt, "wt")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.git(r.repo, "show", ref+":tracked.txt"); got != "version on disk" {
		t.Errorf("saved file = %q", got)
	}
	if got := r.git(r.repo, "show", ref+"^2:tracked.txt"); got != "staged version" {
		t.Errorf("saved index = %q", got)
	}
}

// Same length, same second: git can only tell the two apart by reading the file,
// and does so because the index is no newer than the file.
func TestParkWorktree_KeepsAnEditMadeRightAfterStaging(t *testing.T) {
	r := newParkRepo(t)
	r.git(r.wt, "config", "core.trustctime", "false")
	second := time.Now().Add(-time.Hour).Truncate(time.Second)
	setTime := func(path string) {
		t.Helper()
		if err := os.Chtimes(path, second, second); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(r.wt, "tracked.txt")
	r.write("tracked.txt", "staged\n")
	setTime(file)
	r.git(r.wt, "add", "tracked.txt")
	r.write("tracked.txt", "edited\n")
	setTime(file)
	index, err := indexPath(r.wt)
	if err != nil {
		t.Fatal(err)
	}
	setTime(index)

	ref, err := ParkWorktree(r.wt, "wt")
	if err != nil {
		t.Fatal(err)
	}

	if got := r.git(r.repo, "show", ref+":tracked.txt"); got != "edited" {
		t.Errorf("the saved file reads %q, want the edit", got)
	}
	if got := r.git(r.repo, "show", ref+"^2:tracked.txt"); got != "staged" {
		t.Errorf("the staged content reads %q", got)
	}
}

func TestParkWorktree_KeepsContentThatIsOnlyStaged(t *testing.T) {
	r := newParkRepo(t)
	r.write("tracked.txt", "staged version\n")
	r.git(r.wt, "add", "tracked.txt")
	r.write("tracked.txt", "one\n") // back to what HEAD has

	ref, err := ParkWorktree(r.wt, "wt")
	if err != nil {
		t.Fatal(err)
	}
	if ref == "" {
		t.Fatal("nothing was saved")
	}
	if got := r.git(r.repo, "show", ref+"^2:tracked.txt"); got != "staged version" {
		t.Errorf("saved index = %q", got)
	}
}

func TestParkWorktree_RefusesAnUnresolvedMerge(t *testing.T) {
	r := newParkRepo(t)
	commitFile(t, r.wt, "tracked.txt", "ours\n", "ours")
	commitFile(t, r.repo, "tracked.txt", "theirs\n", "theirs")
	if out, err := gittest.Command(t, r.wt, "merge", "main").CombinedOutput(); err == nil {
		t.Fatalf("the merge was meant to conflict: %s", out)
	}
	// The check a preview uses has to say the same as the real thing.
	if err := CheckParkable(r.wt); !errors.Is(err, ErrCannotPark) || !strings.Contains(err.Error(), "middle of a merge") {
		t.Errorf("CheckParkable = %v; want a refusal that names the merge", err)
	}
	if ref, err := ParkWorktree(r.wt, "wt"); !errors.Is(err, ErrCannotPark) || ref != "" {
		t.Errorf("ParkWorktree = %q, %v; want a refusal", ref, err)
	}
}

func TestVerifySaved_NoticesAWriteDuringTheSave(t *testing.T) {
	for name, file := range map[string]string{
		"a saved file changes": "tracked.txt", "a file appears": "late.txt",
		"an ignored file appears": "late.local", "a secret appears": ".env",
	} {
		t.Run(name, func(t *testing.T) {
			r := newParkRepo(t)
			r.write("tracked.txt", "edited\n")
			index := filepath.Join(t.TempDir(), "index")
			state, err := readGitState(r.wt)
			if err != nil {
				t.Fatal(err)
			}
			if err := state.copyIndex(index); err != nil {
				t.Fatal(err)
			}
			env := []string{"GIT_INDEX_FILE=" + index}
			if _, err := gitLine(r.wt, env, "add", "--all"); err != nil {
				t.Fatal(err)
			}
			if err := verifySaved(r.wt, env, "HEAD"); err != nil {
				t.Fatalf("before the write: %v", err)
			}

			r.write(file, "written meanwhile\n")

			err = verifySaved(r.wt, env, "HEAD")
			if !errors.Is(err, ErrCannotPark) || !strings.Contains(err.Error(), "changed while") {
				t.Errorf("err = %v; want a refusal that says it changed", err)
			}
		})
	}
}

// A `git add` or a commit during the save changes no file on disk, and both live
// in what git deletes with the folder. The clean filter runs in the middle of
// the save, which is the only one that sets an index of its own.
func TestParkWorktree_NoticesGitChangesDuringTheSave(t *testing.T) {
	for name, meanwhile := range map[string]string{
		"staged":    `git -C "$wt" update-index --cacheinfo "100644,$(echo late | git -C "$wt" hash-object -w --stdin),gone.txt"`,
		"committed": `git -C "$wt" commit -q --allow-empty -m late`,
	} {
		t.Run(name, func(t *testing.T) {
			r := newParkRepo(t)
			r.git(r.wt, "checkout", "-q", "--detach")
			script := filepath.Join(t.TempDir(), "clean")
			body := "wt='" + r.wt + "'\nif [ -n \"$GIT_INDEX_FILE\" ] && [ ! -e \"$0.ran\" ]; then\n  : > \"$0.ran\"\n  unset GIT_INDEX_FILE GIT_DIR GIT_WORK_TREE GIT_PREFIX\n  " + meanwhile + "\nfi >&2\ncat\n"
			if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			r.git(r.repo, "config", "filter.meanwhile.clean", "sh '"+script+"'")
			attributes := filepath.Join(t.TempDir(), "attributes")
			r.git(r.repo, "config", "core.attributesFile", attributes)
			if err := os.WriteFile(attributes, []byte("tracked.txt filter=meanwhile\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			r.write("tracked.txt", "edited\n")

			ref, err := ParkWorktree(r.wt, "wt")

			if _, statErr := os.Stat(script + ".ran"); statErr != nil {
				t.Fatal("setup: nothing happened during the save")
			}
			if !errors.Is(err, ErrCannotPark) || ref != "" {
				t.Errorf("ParkWorktree = %q, %v; want a refusal", ref, err)
			}
			if refs := r.git(r.repo, "for-each-ref", ParkedRefPrefix); refs != "" {
				t.Errorf("a refused save left a ref: %s", refs)
			}
		})
	}
}

// Git's hooks get GIT_DIR and more, and a sweep is started by one.
func TestParkWorktree_IgnoresTheRepositoryOfAHook(t *testing.T) {
	r, other := newParkRepo(t), newParkRepo(t)
	r.write("tracked.txt", "edited\n")
	hook := map[string]string{
		"GIT_DIR": filepath.Join(other.repo, ".git"), "GIT_WORK_TREE": other.repo,
		"GIT_INDEX_FILE": filepath.Join(other.repo, ".git", "index"),
	}
	for name, value := range hook {
		t.Setenv(name, value)
	}

	if dirty, err := HasUncommittedChanges(r.wt); err != nil || !dirty {
		t.Errorf("local edit hidden by the hook environment: dirty=%v, err=%v", dirty, err)
	}
	if dirty, err := HasUncommittedChanges(other.repo); err != nil || dirty {
		t.Errorf("unrelated checkout: dirty=%v, err=%v", dirty, err)
	}

	ref, err := ParkWorktree(r.wt, "wt")
	if err != nil {
		t.Fatal(err)
	}

	if got := r.git(r.repo, "show", ref+":tracked.txt"); got != "edited" {
		t.Errorf("the saved file reads %q", got)
	}
	if refs := other.git(other.repo, "for-each-ref", ParkedRefPrefix); refs != "" {
		t.Errorf("the hook's repository got the ref: %s", refs)
	}

	if err := ForgetInheritedRepository(); err != nil {
		t.Fatal(err)
	}
	for name := range hook {
		if value, set := os.LookupEnv(name); set {
			t.Errorf("%s is still %q", name, value)
		}
	}
}

func TestParkWorktree_RefusesASecretThatAppearsMeanwhile(t *testing.T) {
	r := newParkRepo(t)
	state, err := readGitState(r.wt)
	if err != nil {
		t.Fatal(err)
	}
	r.write(".env", "KEY=made-up\n") // after the first look, in a clean worktree

	if keep, err := commitToKeep(r.wt, state, "wt"); !errors.Is(err, ErrCannotPark) {
		t.Errorf("commitToKeep = %q, %v; want a refusal", keep, err)
	}
}

// A folder that cannot be removed is saved again by the next sweep, which must
// not pile up refs.
func TestParkWorktree_SavingTheSameWorkAgainGivesTheSameRef(t *testing.T) {
	r := newParkRepo(t)
	r.write("tracked.txt", "staged\n")
	r.git(r.wt, "add", "tracked.txt")
	r.write("tracked.txt", "edited\n")
	first, err := ParkWorktree(r.wt, "wt")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // git keeps whole seconds

	second, err := ParkWorktree(r.wt, "wt")

	if err != nil || first == "" || second != first {
		t.Errorf("refs = %q, %q (err=%v); want the same one twice", first, second, err)
	}
	r.write("tracked.txt", "edited again\n")
	if third, err := ParkWorktree(r.wt, "wt"); err != nil || third == first {
		t.Errorf("new work got the ref %q (err=%v), want another one", third, err)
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
	setTime := func(at time.Time, names ...string) {
		t.Helper()
		for _, name := range names {
			if err := os.Chtimes(filepath.Join(r.wt, name), at, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got, err := UncommittedActivity(r.wt); err != nil || !got.IsZero() {
		t.Fatalf("clean worktree: %v, %v; want the zero time", got, err)
	}
	r.write("old.txt", "x")
	r.write("new/recent.txt", "x")
	recent := time.Now().Add(-time.Hour).Truncate(time.Second)
	setTime(recent.Add(-48*time.Hour), "old.txt", "new", ".")
	setTime(recent, "new/recent.txt")
	if got, err := UncommittedActivity(r.wt); err != nil || !got.Equal(recent) {
		t.Errorf("UncommittedActivity = %v, %v; want %v", got, err, recent)
	}

	// A file that is moved in keeps its old time, and its folder does not.
	moved := recent.Add(5 * time.Minute)
	setTime(moved, "new")
	if got, err := UncommittedActivity(r.wt); err != nil || !got.Equal(moved) {
		t.Errorf("after moving a file in: %v, %v; want %v", got, err, moved)
	}

	// A folder that is moved in keeps its old time as well, however deep the file
	// is. The first folder that was here before is the one that changes.
	r.write("here/in/deep/notes.md", "x")
	setTime(recent.Add(-48*time.Hour), "here/in/deep/notes.md", "here/in/deep", "here/in", ".")
	movedFolder := recent.Add(7 * time.Minute)
	setTime(movedFolder, "here")
	if got, err := UncommittedActivity(r.wt); err != nil || !got.Equal(movedFolder) {
		t.Errorf("after moving a folder in: %v, %v; want %v", got, err, movedFolder)
	}

	// An ignored file that would be saved counts, and build output does not.
	newer := recent.Add(10 * time.Minute)
	commitFile(t, r.wt, ".gitignore", "*.log\nsettings.json\n", "ignore settings")
	r.write("settings.json", "x")
	r.write("run.log", "x")
	setTime(newer.Add(time.Minute), "run.log")
	setTime(newer, "settings.json")
	setTime(recent, ".")
	if got, err := UncommittedActivity(r.wt); err != nil || !got.Equal(newer) {
		t.Errorf("with an ignored settings file: %v, %v; want %v", got, err, newer)
	}

	// Staging a file changes nothing but the index.
	r.git(r.wt, "add", "old.txt")
	if got, err := UncommittedActivity(r.wt); err != nil || time.Since(got) > time.Minute {
		t.Errorf("after staging an old file: %v, %v; want just now", got, err)
	}
	gitDir := r.git(r.wt, "rev-parse", "--absolute-git-dir")
	if err := os.Chtimes(filepath.Join(gitDir, "index"), recent, recent); err != nil {
		t.Fatal(err)
	}

	// Deleting is an edit too, and only the folder remembers when.
	if err := os.RemoveAll(filepath.Join(r.wt, "docs")); err != nil {
		t.Fatal(err)
	}
	if got, err := UncommittedActivity(r.wt); err != nil || time.Since(got) > time.Minute {
		t.Errorf("after deleting a folder: %v, %v; want just now", got, err)
	}
	// With a file in its place, the path below it is no directory any more.
	r.write("docs", "x")
	setTime(recent, "docs", ".")
	if got, err := UncommittedActivity(r.wt); err != nil || !got.Equal(newer) {
		t.Errorf("with a file where a folder was: %v, %v; want %v", got, err, newer)
	}
}

// An ignored file removed from the index can appear as both a staged
// deletion and ignored work on disk. There is only one file to save.
func TestCheckParkableCountsIgnoredFileOnce(t *testing.T) {
	r := newParkRepo(t)
	r.write("notes", "tracked\n")
	r.git(r.wt, "add", "notes")
	r.write(".gitignore", "/notes\n")
	r.git(r.wt, "add", ".gitignore")
	r.git(r.wt, "commit", "-m", "track ignored file")
	r.git(r.wt, "rm", "--cached", "notes")
	path := filepath.Join(r.wt, "notes")
	if err := os.Truncate(path, MaxParkedBytes/2+1); err != nil {
		t.Fatal(err)
	}
	if err := CheckParkable(r.wt); err != nil {
		t.Errorf("one file under the limit was refused: %v", err)
	}
	if err := os.Truncate(path, MaxParkedBytes+1); err != nil {
		t.Fatal(err)
	}
	if err := CheckParkable(r.wt); !errors.Is(err, ErrCannotPark) {
		t.Errorf("oversized ignored file was not counted: %v", err)
	}
}

func TestCheckParkableExecutableBit(t *testing.T) {
	r := newParkRepo(t)
	r.git(r.wt, "config", "core.fileMode", "true")
	r.write("tool", "")
	path := filepath.Join(r.wt, "tool")
	if err := os.Truncate(path, MaxParkedBytes/2+1); err != nil {
		t.Fatal(err)
	}
	r.git(r.wt, "add", "tool")
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := r.git(r.wt, "diff", "--name-only"); got != "tool" {
		t.Fatalf("fixture has no mode change: %q", got)
	}
	if err := CheckParkable(r.wt); err != nil {
		t.Errorf("counted identical staged content twice after chmod: %v", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("different"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := CheckParkable(r.wt); !errors.Is(err, ErrCannotPark) {
		t.Errorf("missed a real edit alongside the mode change: %v", err)
	}
}

func TestCheckParkableDirectoryBecomesFile(t *testing.T) {
	r := newParkRepo(t)
	if err := os.Rename(filepath.Join(r.wt, "docs"), filepath.Join(r.wt, "renamed")); err != nil {
		t.Fatal(err)
	}
	r.write("docs", "a file now")
	if err := CheckParkable(r.wt); err != nil {
		t.Errorf("deleted child treated as unreadable: %v", err)
	}
}

func TestCheckParkableUnreadableDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can inspect the directory")
	}
	r := newParkRepo(t)
	folder := filepath.Join(r.wt, "docs")
	if err := os.Chmod(folder, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(folder, 0o700) })
	if err := CheckParkable(r.wt); err == nil {
		t.Error("accepted a directory with unknown contents")
	}
}

// Staged content is saved as well where the disk no longer has it, so its size
// counts, and once only where the disk still has it.
func TestCheckParkable_CountsStagedContent(t *testing.T) {
	const half = MaxParkedBytes/2 + 1
	r := newParkRepo(t)
	big := filepath.Join(r.wt, "big.bin")
	r.write("big.bin", "")
	if err := os.Truncate(big, half); err != nil {
		t.Fatal(err)
	}
	r.git(r.wt, "add", "big.bin")
	if err := CheckParkable(r.wt); err != nil {
		t.Fatalf("a staged file that is still on disk: %v, want it counted once", err)
	}

	// The same size with other content: what is staged and what is on disk are
	// two files to save, and together too much.
	f, err := os.OpenFile(big, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("changed"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	const want = "201 MiB of uncommitted files is more than the 200 MiB limit"
	if err := CheckParkable(r.wt); !errors.Is(err, ErrCannotPark) || !strings.Contains(err.Error(), want) {
		t.Errorf("staged and edited since: %v, want %q", err, want)
	}

	// Removed from disk, one of them is left, and that fits.
	if err := os.Remove(big); err != nil {
		t.Fatal(err)
	}
	if err := CheckParkable(r.wt); err != nil {
		t.Errorf("staged and then deleted: %v, want it to fit", err)
	}
	r.write("big.bin", "")
	if err := os.Truncate(big, MaxParkedBytes+1); err != nil {
		t.Fatal(err)
	}
	r.git(r.wt, "add", "big.bin")
	if err := os.Remove(big); err != nil {
		t.Fatal(err)
	}
	if err := CheckParkable(r.wt); !errors.Is(err, ErrCannotPark) || !strings.Contains(err.Error(), want) {
		t.Errorf("too much staged and then deleted: %v, want %q", err, want)
	}
}

// Looking at an ignored link must not wait for whatever it leads to.
func TestCheckParkable_DoesNotOpenAPipe(t *testing.T) {
	r := newParkRepo(t)
	pipe := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skipf("no named pipes here: %v", err)
	}
	if err := os.Symlink(pipe, filepath.Join(r.wt, "socket.local")); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- CheckParkable(r.wt) }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("CheckParkable = %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("CheckParkable waits for the pipe")
	}
}
