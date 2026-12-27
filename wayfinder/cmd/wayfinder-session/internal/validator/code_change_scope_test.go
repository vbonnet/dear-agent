package validator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// These tests cover what the code-change check counts as the change: which
// changed paths show that code changed, which uncommitted files make the
// committed change untrustworthy, and how it tells the session's own
// documents from the change however the session folder is named.

// onMain is a code repository whose checked-out branch starts at origin/main
// with no change of its own yet.
func onMain(t *testing.T) fixRepo {
	t.Helper()
	repo := newCodeRepo(t)
	repo.run(t, "reset", "--quiet", "--hard", "main")
	return repo
}

// A change to documentation alone is not an implementation, whatever the
// repository around it holds.
func TestCodeChange_DocumentationIsNotACodeChange(t *testing.T) {
	infrastructure := &status.StatusV2{ProjectType: status.ProjectTypeInfrastructure}
	for name, st := range map[string]*status.StatusV2{"feature": feature(), "bugfix": bugfix(), "infrastructure": infrastructure} {
		t.Run(name, func(t *testing.T) {
			repo := onMain(t)
			repo.commit(t, "docs", map[string]string{
				"README.md":          "# greet\n\nNow says bye.\n",
				"docs/guide.rst":     "Guide\n=====\n",
				"greet/CHANGELOG.md": "- Bye\n",
				"NOTES.txt":          "notes\n",
			})
			_, _, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, "main")), st)
			wantRejection(t, err, "changes only documentation: NOTES.txt, README.md, docs/guide.rst, greet/CHANGELOG.md")
		})
	}
	t.Run("a build input is a code change", func(t *testing.T) {
		repo := onMain(t)
		repo.commit(t, "go 1.26", map[string]string{"go.mod": "module example.com/greet\n\ngo 1.26.0\n"})
		if _, stamp, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, "main")), feature()); err != nil || !strings.HasSuffix(stamp, ", 1 file)") {
			t.Errorf("got %q, %v; want go.mod counted as the change", stamp, err)
		}
	})
	t.Run("a feature needs source, tests or a build input", func(t *testing.T) {
		repo := onMain(t)
		repo.commit(t, "settings", map[string]string{".golangci.yml": "version: \"2\"\n"})
		_, _, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, "main")), feature())
		wantRejection(t, err, "changes no source, test or build file: .golangci.yml")
	})
	t.Run("infrastructure counts its configuration", func(t *testing.T) {
		repo := onMain(t)
		repo.commit(t, "ci", map[string]string{".github/workflows/ci.yml": "on: push\n", "README.md": "# greet\n"})
		if _, _, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, "main")), infrastructure); err != nil {
			t.Errorf("an infrastructure change to CI configuration was rejected: %v", err)
		}
	})
}

// The build runs in the worktree, so an uncommitted change to what the build
// reads makes it test something the commit is not.
func TestCodeChange_UncommittedBuildInputs(t *testing.T) {
	repo := newCodeRepo(t)
	session := newSessionDir(t, declareRepo(repo.dir, "main"))
	for _, file := range []string{"go.mod", "go.sum", "go.work", "greet/package.json", "package-lock.json", "Cargo.toml", "pyproject.toml", "requirements-dev.txt", "Makefile", "build.gradle.kts"} {
		t.Run(file, func(t *testing.T) {
			repo.write(t, map[string]string{file: "changed\n"})
			_, _, err := checkCodeChange(t, session, feature())
			wantRejection(t, err, "has uncommitted changes: "+file)
			repo.run(t, "checkout", "--quiet", "--", ".")
			repo.run(t, "clean", "-fdq")
		})
	}
	t.Run("uncommitted documentation does not block", func(t *testing.T) {
		repo.write(t, map[string]string{"README.md": "draft\n"})
		defer repo.run(t, "clean", "-fdq")
		if _, _, err := checkCodeChange(t, session, feature()); err != nil {
			t.Errorf("an uncommitted README blocked BUILD: %v", err)
		}
	})
}

// However the session folder is written, its own documents are not the change.
func TestCodeChange_SessionFolderByAnyPath(t *testing.T) {
	repo := onMain(t)
	repo.commit(t, "BUILD documents", map[string]string{
		"sessions/add-bye/BUILD-evidence.md":   buildEvidence(""),
		"sessions/add-bye/WAYFINDER-STATUS.md": "status",
	})
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo.dir, link); err != nil {
		t.Fatal(err)
	}
	st := feature()
	st.Repository = repo.dir
	t.Chdir(repo.dir)
	for _, session := range []string{
		"sessions/add-bye",
		"./sessions/../sessions/add-bye",
		filepath.Join(link, "sessions", "add-bye"),
	} {
		t.Run(session, func(t *testing.T) {
			_, _, err := checkCodeChange(t, session, st)
			wantRejection(t, err, "has no committed change between")
		})
	}
	t.Run("a relative status repository", func(t *testing.T) {
		st := feature()
		st.Repository = "../.."
		_, _, err := checkCodeChange(t, "sessions/add-bye", st)
		wantRejection(t, err, "has no committed change between")
	})
}

// The code-change check and the fail-first proof look at one repository and
// one base, so a session cannot build one change and prove another.
func TestBuildCode_SectionsNameOneRepository(t *testing.T) {
	change, fix := newCodeRepo(t), newFixRepo(t)
	sections := func(changeRepo, changeBase, fixRepo, fixBase string) string {
		return "## Code change\n\n- Repo: " + changeRepo + "\n- Base: " + changeBase +
			"\n\n## Fail-first proof\n\n- Repo: " + fixRepo + "\n- Base: " + fixBase + "\n- Test: ./calc TestAbsNegative\n"
	}
	both := func(t *testing.T, session string) (error, error) {
		t.Helper()
		_, _, changeErr := checkCodeChange(t, session, bugfix())
		return changeErr, validateFailFirstProof(session, status.PhaseV2Build, bugfix(), &GateLedger{})
	}
	t.Run("different repositories", func(t *testing.T) {
		changeErr, fixErr := both(t, newSessionDir(t, sections(change.dir, "main", fix.dir, "main")))
		for _, err := range []error{changeErr, fixErr} {
			wantRejection(t, err, "Code change names Repo "+change.dir+" and Fail-first proof names Repo "+fix.dir)
		}
	})
	t.Run("different bases", func(t *testing.T) {
		changeErr, fixErr := both(t, newSessionDir(t, sections(fix.dir, "main", fix.dir, "fix~1")))
		for _, err := range []error{changeErr, fixErr} {
			wantRejection(t, err, `Code change names Base "main" and Fail-first proof names Base "fix~1"`)
		}
	})
	t.Run("one repository written two ways", func(t *testing.T) {
		session := t.TempDir()
		relative, err := filepath.Rel(session, fix.dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(session, "BUILD-evidence.md"), []byte(buildEvidence(sections(fix.dir, "main", relative+"/.", "main"))), 0o600); err != nil {
			t.Fatal(err)
		}
		changeErr, fixErr := both(t, session)
		if changeErr != nil || fixErr != nil {
			t.Errorf("rejected one repository named two ways: %v; %v", changeErr, fixErr)
		}
	})
}

// Gate 9 and the code-change check share one set of source types, so a
// React change to .tsx or .jsx files is code to both.
func TestCodeChange_ReactComponentsAreCode(t *testing.T) {
	for _, component := range []string{"src/App.tsx", "src/List.jsx"} {
		t.Run(component, func(t *testing.T) {
			repo := fixRepo{dir: canonicalTempDir(t), git: gittest.New(t)}
			repo.run(t, "init", "--quiet")
			repo.git.HardenRepo(t, repo.dir)
			repo.commit(t, "start", map[string]string{
				"package.json": `{"name": "web", "scripts": {"build": "tsc", "test": "jest"}}` + "\n",
				component:      "export const View = () => null;\n",
			})
			repo.run(t, "update-ref", "refs/remotes/origin/main", "HEAD")
			repo.commit(t, "change the component", map[string]string{component: "export const View = () => 'changed';\n"})
			if _, stamp, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, "")), feature()); err != nil || !strings.HasSuffix(stamp, ", 1 file)") {
				t.Errorf("got %q, %v; want %s counted as the change", stamp, err, component)
			}
			files, err := findCodeFiles(repo.dir)
			if err != nil || len(files) != 1 {
				t.Fatalf("Gate 9 found %v, %v; want the component", files, err)
			}
			if language, err := detectLanguage(files); err != nil || language != "javascript" {
				t.Errorf("Gate 9 reads %s as %q, %v; want javascript", component, language, err)
			}
		})
	}
}

// The build reads more than the Repo directory: an ancestor go.mod or
// go.work, sibling packages, test fixtures, embedded assets. So the check
// looks at the whole worktree, from its top, and lets through only prose and
// the session's own Wayfinder files.
func TestCodeChange_UncommittedChangesAnywhereInTheWorktree(t *testing.T) {
	repo := newCodeRepo(t)
	repo.commit(t, "a sibling package", map[string]string{"shout/shout.go": "package shout\n"})
	session := filepath.Join(repo.dir, "sessions", "add-bye")
	repo.commit(t, "BUILD documents", map[string]string{"sessions/add-bye/BUILD-evidence.md": buildEvidence(declareRepo("../../greet", "main"))})
	st := feature()
	st.Repository = repo.dir
	clean := func(t *testing.T) {
		t.Helper()
		repo.run(t, "checkout", "--quiet", "--", ".")
		repo.run(t, "clean", "-fdq")
	}
	if _, _, err := checkCodeChange(t, session, st); err != nil {
		t.Fatalf("a clean worktree was rejected: %v", err)
	}
	for _, file := range []string{
		"go.mod",                           // the module the Repo directory is in
		"go.work",                          // a workspace above it
		"shout/shout.go",                   // a sibling package it may import
		"greet/testdata/golden.txt",        // a test fixture, whatever its type
		"greet/assets/logo.svg",            // an embedded asset
		"deploy/main.tf",                   // infrastructure
		"sessions/add-bye/fixture.json",    // a non-Wayfinder file beside the session
		"sessions/add-bye/greet/helper.go", // code inside the session folder
	} {
		t.Run(file, func(t *testing.T) {
			defer clean(t)
			repo.write(t, map[string]string{file: "changed\n"})
			_, _, err := checkCodeChange(t, session, st)
			wantRejection(t, err, "has uncommitted changes: "+file)
		})
	}
	t.Run("prose and the session's own files do not block", func(t *testing.T) {
		defer clean(t)
		repo.write(t, map[string]string{
			"README.md":                                   "draft\n",
			"greet/NOTES.txt":                             "draft\n",
			"sessions/add-bye/BUILD-evidence.md":          buildEvidence(declareRepo("../../greet", "main")) + "more\n",
			"sessions/add-bye/WAYFINDER-HISTORY.jsonl":    "{}\n",
			"sessions/add-bye/.wayfinder-cache/gate.json": "{}\n",
			"sessions/add-bye/.wayfinder/state":           "state\n",
		})
		if _, _, err := checkCodeChange(t, session, st); err != nil {
			t.Errorf("rejected: %v", err)
		}
	})
	t.Run("ignored files do not block", func(t *testing.T) {
		defer clean(t)
		repo.commit(t, "ignore build output", map[string]string{".gitignore": "/bin/\n"})
		defer repo.run(t, "reset", "--quiet", "--hard", "HEAD~1")
		repo.write(t, map[string]string{"bin/greet": "binary\n"})
		if _, _, err := checkCodeChange(t, session, st); err != nil {
			t.Errorf("rejected: %v", err)
		}
	})
}

// A bugfix that names its repository only in the Fail-first proof is checked
// there, also when its change is documentation alone and the status names
// another repository that holds a real change.
func TestCodeChange_BugfixUsesTheFailFirstRepo(t *testing.T) {
	docsOnly := onMain(t)
	docsOnly.commit(t, "docs", map[string]string{"README.md": "# greet\n\nFixed.\n"})
	elsewhere := newCodeRepo(t)
	st := bugfix()
	st.Repository = elsewhere.dir
	for name, section := range map[string]string{
		"a test":  "## Fail-first proof\n\n- Repo: " + docsOnly.dir + "\n- Base: main\n- Test: ./greet TestHello\n",
		"waived":  "## Fail-first proof\n\n- Repo: " + docsOnly.dir + "\n- Waived: the defect is in prose that no Go test can read\n",
		"no base": "## Fail-first proof\n\n- Repo: " + docsOnly.dir + "\n- Test: ./greet TestHello\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := checkCodeChange(t, newSessionDir(t, section), st)
			wantRejection(t, err, "the change in "+docsOnly.dir)
			wantRejection(t, err, "changes only documentation: README.md")
		})
	}
}

// A No code change line skips the code-change check, not the choice of
// repository: a bugfix that waives the code change but proves its fix in a
// repository builds and tests that repository, as the fail-first proof does.
func TestCodeChange_NoCodeChangeKeepsTheFailFirstRepo(t *testing.T) {
	repo := fixRepo{dir: canonicalTempDir(t), git: gittest.New(t)}
	repo.run(t, "init", "--quiet")
	repo.git.HardenRepo(t, repo.dir)
	repo.commit(t, "bug", map[string]string{"go.mod": "module example.com/calc\n\ngo 1.26\n", "calc/calc.go": buggyAbs})
	repo.run(t, "checkout", "--quiet", "-b", "fix")
	repo.commit(t, "fix", map[string]string{
		"calc/calc.go":     fixedAbs,
		"calc/abs_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestAbsNegative(t *testing.T) {\n\tif Abs(-2) != 2 {\n\t\tt.Fatal(Abs(-2))\n\t}\n}\n",
	})
	section := "## Code change\n\n- No code change: the defect was only in how a value was read\n\n" +
		"## Fail-first proof\n\n- Repo: " + repo.dir + "\n- Base: main\n- Test: ./calc TestAbsNegative\n"
	dir, stamp, err := checkCodeChange(t, newSessionDir(t, section), bugfix())
	if err != nil {
		t.Fatalf("rejected: %v", err)
	}
	if dir != repo.dir {
		t.Errorf("hands on %s, want the fail-first proof's repository %s", dir, repo.dir)
	}
	if !strings.Contains(stamp, "code-change=skipped (no code change: ") {
		t.Errorf("stamp = %q, want the code change recorded as skipped", stamp)
	}
	if testing.Short() {
		return
	}
	t.Run("through CanCompletePhase", func(t *testing.T) {
		stamp, err := completeBuild(t, status.ProjectTypeBugfix, "", newSessionDir(t, section))
		if err != nil {
			t.Fatalf("rejected: %v", err)
		}
		for _, gate := range []string{"fail-first=passed", "build=passed", "tests=passed"} {
			if !strings.Contains(stamp, gate) {
				t.Errorf("stamp %q lacks %s: the build and tests did not run where the fix was proved", stamp, gate)
			}
		}
	})
}

// A file under testdata is a test input, not prose, committed or not: the
// uncommitted check already counts it, and the committed change must too.
func TestCodeChange_TestdataIsNotDocumentation(t *testing.T) {
	fixture := map[string]string{"greet/testdata/greeting.txt": "howdy\n"}
	t.Run("infrastructure", func(t *testing.T) {
		repo := onMain(t)
		repo.commit(t, "fixture", fixture)
		infrastructure := &status.StatusV2{ProjectType: status.ProjectTypeInfrastructure}
		if _, _, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, "main")), infrastructure); err != nil {
			t.Errorf("a committed fixture was counted as documentation: %v", err)
		}
	})
	t.Run("feature", func(t *testing.T) {
		repo := onMain(t)
		repo.commit(t, "fixture", fixture)
		_, _, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, "main")), feature())
		wantRejection(t, err, "changes no source, test or build file: greet/testdata/greeting.txt")
	})
}
