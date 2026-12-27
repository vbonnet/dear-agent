package validator

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// These tests run the code-change check alone against real Git worktrees.
// The build and test gates it hands the repository to are covered through
// CanCompletePhase in code_change_build_test.go.

func feature() *status.StatusV2 { return &status.StatusV2{ProjectType: status.ProjectTypeFeature} }

// declareRepo is a Code change section naming repo and, if given, base.
func declareRepo(repo, base string) string {
	section := "## Code change\n\n- Repo: `" + repo + "`\n"
	if base != "" {
		section += "- Base: " + base + "\n"
	}
	return section
}

// checkCodeChange runs the check and returns the directory it hands on and
// the ledger it wrote.
func checkCodeChange(t *testing.T, sessionDir string, st *status.StatusV2) (string, string, error) {
	t.Helper()
	ledger := &GateLedger{}
	code, err := validateCodeChange(sessionDir, status.PhaseV2Build, st, ledger)
	return code.dir, ledger.Stamp(), err
}

func TestCodeChange_ChecksTheDeclaredRepo(t *testing.T) {
	repo := newCodeRepo(t)
	base := repo.run(t, "rev-parse", "main")
	head := repo.run(t, "rev-parse", "HEAD")
	wantStamp := "code-change=passed (" + repo.dir + " " + base[:12] + ".." + head[:12] + ", 2 files)"

	for name, section := range map[string]string{
		"declared base":                 declareRepo(repo.dir, "main"),
		"origin's default branch":       declareRepo(repo.dir, ""),
		"repo and base from fail-first": "## Fail-first proof\n\n- Repo: " + repo.dir + "\n- Base: main\n- Test: ./greet TestBye\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir, stamp, err := checkCodeChange(t, newSessionDir(t, section), feature())
			if err != nil {
				t.Fatalf("rejected: %v", err)
			}
			if dir != repo.dir {
				t.Errorf("hands on %s, want the code repository %s", dir, repo.dir)
			}
			if stamp != wantStamp {
				t.Errorf("stamp = %q, want %q", stamp, wantStamp)
			}
		})
	}
	t.Run("the status's repository", func(t *testing.T) {
		st := feature()
		st.Repository = repo.dir
		dir, _, err := checkCodeChange(t, newSessionDir(t, ""), st)
		if err != nil || dir != repo.dir {
			t.Fatalf("got %s, %v; want %s", dir, err, repo.dir)
		}
	})
	t.Run("a remote name in the status falls back to the session folder", func(t *testing.T) {
		st := feature()
		st.Repository = "vbonnet/dear-agent"
		_, _, err := checkCodeChange(t, newSessionDir(t, ""), st)
		wantRejection(t, err, "the session folder")
	})
}

func TestCodeChange_RequiresACommittedChange(t *testing.T) {
	repo := newCodeRepo(t)
	section := newSessionDir(t, declareRepo(repo.dir, ""))

	repo.write(t, map[string]string{"greet/extra.go": "package greet\n"})
	_, _, err := checkCodeChange(t, section, feature())
	wantRejection(t, err, "has uncommitted changes: greet/extra.go")
	repo.run(t, "clean", "-fdq")

	// Once origin/main holds the change, nothing separates the two sides.
	repo.run(t, "update-ref", "refs/remotes/origin/main", "HEAD")
	_, _, err = checkCodeChange(t, section, feature())
	wantRejection(t, err, "has no committed change: origin/main already contains HEAD")
	if !strings.Contains(err.Error(), "## Code change") {
		t.Errorf("the error does not show the section to add:\n%v", err)
	}
	if _, _, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, "HEAD~1")), feature()); err != nil {
		t.Errorf("an explicit base before the change was rejected: %v", err)
	}

	repo.run(t, "update-ref", "-d", "refs/remotes/origin/main")
	_, _, err = checkCodeChange(t, section, feature())
	wantRejection(t, err, "cannot find the commit the change in "+repo.dir+" starts from (tried origin/HEAD, origin/main, origin/master)")

	_, _, err = checkCodeChange(t, newSessionDir(t, declareRepo(t.TempDir(), "main")), feature())
	wantRejection(t, err, "is not in a Git worktree")
}

// When the session folder sits in the code repository, the session's own
// documents change on every phase and are not a code change.
func TestCodeChange_SessionDocumentsAreNotAChange(t *testing.T) {
	repo := newCodeRepo(t)
	repo.run(t, "reset", "--quiet", "--hard", "main")
	session := filepath.Join(repo.dir, "sessions", "add-bye")
	repo.commit(t, "BUILD documents", map[string]string{
		"sessions/add-bye/BUILD-evidence.md":       buildEvidence(""),
		"sessions/add-bye/WAYFINDER-STATUS.md":     "status",
		"sessions/add-bye/WAYFINDER-HISTORY.jsonl": "{}",
		"sessions/add-bye/ARCHITECTURE.md":         "architecture",
		"sessions/add-bye/ADR-001-choice.md":       "decision",
		"sessions/add-bye/.wayfinder/state":        "state",
	})
	st := feature()
	st.Repository = repo.dir
	_, _, err := checkCodeChange(t, session, st)
	wantRejection(t, err, "has no committed change between")

	repo.commit(t, "add Bye", map[string]string{"greet/greet.go": greetAfter})
	_, stamp, err := checkCodeChange(t, session, st)
	if err != nil {
		t.Fatalf("a real change beside the documents was rejected: %v", err)
	}
	if !strings.HasSuffix(stamp, ", 1 file)") {
		t.Errorf("stamp = %q, want only greet/greet.go counted", stamp)
	}

	// The same names elsewhere in the repository are ordinary files.
	repo.commit(t, "notes", map[string]string{"docs/BUILD-notes.md": "notes"})
	if _, stamp, err := checkCodeChange(t, session, st); err != nil || !strings.HasSuffix(stamp, ", 2 files)") {
		t.Errorf("got %q, %v; want docs/BUILD-notes.md counted", stamp, err)
	}
}

func TestCodeChange_ProjectTypes(t *testing.T) {
	// A repository whose change has no code the gates recognise.
	docs := fixRepo{dir: canonicalTempDir(t), git: gittest.New(t)}
	docs.run(t, "init", "--quiet")
	docs.git.HardenRepo(t, docs.dir)
	docs.commit(t, "start", map[string]string{"main.tf": "# start\n"})
	docs.run(t, "update-ref", "refs/remotes/origin/main", "HEAD")
	docs.commit(t, "change", map[string]string{"main.tf": "# changed\n"})
	declared := newSessionDir(t, declareRepo(docs.dir, ""))
	empty := newSessionDir(t, "")

	for _, projectType := range []string{status.ProjectTypeFeature, status.ProjectTypeBugfix, status.ProjectTypeRefactor} {
		t.Run(projectType, func(t *testing.T) {
			st := &status.StatusV2{ProjectType: projectType}
			_, _, err := checkCodeChange(t, declared, st)
			wantRejection(t, err, "has no code it recognises")
			_, _, err = checkCodeChange(t, empty, st)
			wantRejection(t, err, "the session folder "+empty)
		})
	}
	t.Run("infrastructure needs a change but no toolchain", func(t *testing.T) {
		st := &status.StatusV2{ProjectType: status.ProjectTypeInfrastructure}
		dir, stamp, err := checkCodeChange(t, declared, st)
		if err != nil || dir != docs.dir || !strings.HasPrefix(stamp, "code-change=passed ("+docs.dir) {
			t.Fatalf("got %s, %q, %v; want a pass naming %s", dir, stamp, err, docs.dir)
		}
		_, _, err = checkCodeChange(t, empty, st)
		wantRejection(t, err, "is not in a Git worktree")
	})
	for _, st := range []*status.StatusV2{{ProjectType: status.ProjectTypeResearch}, {}, nil} {
		dir, stamp, err := checkCodeChange(t, empty, st)
		if err != nil || dir != empty || stamp != "none" {
			t.Errorf("%+v: got %s, %q, %v; want the session folder and no entry", st, dir, stamp, err)
		}
	}
	if code, err := validateCodeChange(empty, status.PhaseV2Retro, feature(), nil); err != nil || code.dir != empty {
		t.Errorf("RETRO: got %s, %v; want the session folder unchecked", code.dir, err)
	}
}

func TestCodeChange_Declaration(t *testing.T) {
	const heading = "## Code change\n\n"
	const reason = "this change only retunes an alert threshold in the dashboard"
	tests := []struct{ name, section, reason string }{
		{name: "too thin", section: heading + "- No code change: config only\n", reason: `reason is too thin (2 words < 8)`},
		{name: "beside a repo", section: heading + "- Repo: ./code\n- No code change: " + reason + "\n", reason: "both names a Repo or Base and says no code changed"},
		{name: "repo is a flag", section: heading + "- Repo: --work-tree=/tmp\n", reason: `Code change Repo "--work-tree=/tmp" starts with a dash`},
		{name: "repo is missing", section: heading + "- Repo: ./nowhere\n", reason: `Code change Repo "./nowhere" is not a directory`},
		{name: "base is a flag", section: heading + "- Repo: .\n- Base: --upload-pack=x\n", reason: `Code change Base "--upload-pack=x" is not a branch or commit`},
		{name: "fail-first base is a flag", section: "## Fail-first proof\n\n- Base: -x\n- Test: ./a TestB\n", reason: `Fail-first proof Base "-x" is not a branch or commit`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := checkCodeChange(t, newSessionDir(t, tt.section), feature())
			wantRejection(t, err, tt.reason)
		})
	}
	t.Run("no code change, with a reason", func(t *testing.T) {
		for _, section := range []string{heading + "- No code change: " + reason + "\n", heading + "- **No code change:** `" + reason + "`\n"} {
			session := newSessionDir(t, section)
			dir, stamp, err := checkCodeChange(t, session, feature())
			if err != nil {
				t.Fatalf("rejected: %v", err)
			}
			if !sameDir(t, dir, session) {
				t.Errorf("hands on %s, want the session folder %s", dir, session)
			}
			if want := "none; code-change=skipped (no code change: " + reason + ")"; stamp != want {
				t.Errorf("stamp = %q, want %q", stamp, want)
			}
		}
	})
	t.Run("an example in a code block is not a declaration", func(t *testing.T) {
		_, _, err := checkCodeChange(t, newSessionDir(t, "```\n"+heading+"- No code change: "+reason+"\n```\n"), feature())
		wantRejection(t, err, "the session folder")
	})
}

// The fail-first proof reads the same Repo and Base when its own section
// names none.
func TestFailFirstGate_FallsBackToTheCodeChangeSection(t *testing.T) {
	repo := newFixRepo(t)
	declared := "## Code change\n\n- Repo: " + repo.dir + "\n- Base: main\n\n## Fail-first proof\n\n- Test: ./calc TestAbsNegative\n"
	ledger := &GateLedger{}
	if err := validateFailFirstProof(writeBuildEvidence(t, declared), status.PhaseV2Build, bugfix(), ledger); err != nil {
		t.Fatalf("rejected: %v", err)
	}
	if got := ledger.Stamp(); got != "fail-first=passed" {
		t.Errorf("recorded %q", got)
	}
	weak := strings.Replace(declared, "TestAbsNegative", "TestAbsPositive", 1)
	wantRejection(t, validateFailFirstProof(writeBuildEvidence(t, weak), status.PhaseV2Build, bugfix(), nil), "also passes without the fix")
}

func TestIsWayfinderDocument(t *testing.T) {
	for name, want := range map[string]bool{
		"BUILD-evidence.md":       true,
		"CHARTER-charter.md":      true,
		"WAYFINDER-STATUS.md":     true,
		"WAYFINDER-HISTORY.jsonl": true,
		"ARCHITECTURE.md":         true,
		"ADR-002-x.md":            true,
		"BUILD-evidence.go":       false,
		"README.md":               false,
		"BUILDING.md":             false,
		"main.go":                 false,
	} {
		if got := isWayfinderDocument(name); got != want {
			t.Errorf("isWayfinderDocument(%q) = %v, want %v", name, got, want)
		}
	}
}

// A Repo reached through a symbolic link is the worktree it points to. The
// code search does not follow a link it is given as its root, so the check
// hands on the directory the link resolves to.
func TestCodeChange_RepoThroughASymlink(t *testing.T) {
	repo := newCodeRepo(t)
	link := filepath.Join(t.TempDir(), "code")
	if err := os.Symlink(repo.dir, link); err != nil {
		t.Fatal(err)
	}
	want, err := canonicalPath(repo.dir)
	if err != nil {
		t.Fatal(err)
	}
	declared := feature()
	fromStatus := feature()
	fromStatus.Repository = link
	for name, run := range map[string]struct {
		session string
		st      *status.StatusV2
	}{
		"declared Repo":         {newSessionDir(t, declareRepo(link, "main")), declared},
		"the status repository": {newSessionDir(t, ""), fromStatus},
	} {
		t.Run(name, func(t *testing.T) {
			dir, _, err := checkCodeChange(t, run.session, run.st)
			if err != nil {
				t.Fatalf("a Repo given through a link was rejected: %v", err)
			}
			if dir != want {
				t.Errorf("hands on %s, want the directory the link resolves to, %s", dir, want)
			}
		})
	}
}

// The changed paths are read from the top of the worktree whatever the
// repository's diff settings say. With diff.relative set, git diff run in a
// Repo below the top names paths from there, and the session-document filter
// and every check after it would read them as paths from the top.
func TestCodeChange_PathsAreFromTheTopWhateverDiffRelativeSays(t *testing.T) {
	repo := newCodeRepo(t)
	greet := filepath.Join(repo.dir, "greet")
	for _, relative := range []string{"false", "true"} {
		t.Run("diff.relative="+relative, func(t *testing.T) {
			repo.run(t, "config", "diff.relative", relative)
			change, err := inspectCodeChange(t.Context(), greet, "main", t.TempDir(), greet)
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"greet/bye_test.go", "greet/greet.go"}; !slices.Equal(change.files, want) {
				t.Errorf("files = %v, want %v", change.files, want)
			}
		})
	}
}

// sameDir reports whether two paths name one directory. BUILD names the
// directory it hands on with its links followed, and the temporary directory
// is itself reached through a link on macOS, so the strings can differ.
func sameDir(t *testing.T, a, b string) bool {
	t.Helper()
	first, err := os.Stat(a)
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.Stat(b)
	if err != nil {
		t.Fatal(err)
	}
	return os.SameFile(first, second)
}

// WAYFINDER- names a session document only when the file is not source code.
func TestWayfinderPrefixedSourceCountsAsCode(t *testing.T) {
	r := onMain(t)
	r.commit(t, "add helper", map[string]string{
		"greet/WAYFINDER-util.go": "package greet\n\nconst Value = 1\n",
		"greet/BUILD-evidence.md": buildEvidence(declareRepo(r.dir, "main")),
	})
	stamp, err := completeBuild(t, "feature", "", filepath.Join(r.dir, "greet"))
	if err != nil {
		t.Fatal(stamp, err)
	}
}
