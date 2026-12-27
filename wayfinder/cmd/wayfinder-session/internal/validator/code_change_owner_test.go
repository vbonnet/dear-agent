package validator

import (
	"maps"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// These tests cover the rule that decides whether a changed code file was
// checked: its owning project directory, the nearest directory at or above it
// with a manifest for its language, must be where a build of that language
// ran, or above where one ran. Each changed file is judged on its own, so a
// broken package beside a built one never passes.

// changeIn is a Go module whose base also commits base, and whose change
// commits change. It returns the repository and the base commit.
func changeIn(t *testing.T, base, change map[string]string) (fixRepo, string) {
	t.Helper()
	repo := onMain(t)
	if len(base) > 0 {
		repo.commit(t, "base", base)
	}
	commit := repo.run(t, "rev-parse", "HEAD")
	repo.commit(t, "change", change)
	return repo, commit
}

// A project declared inside a testdata directory is a normal project: only a
// testdata directory below Repo makes a module a fixture.
func TestCodeChange_RepoUnderTestdataIsAProject(t *testing.T) {
	base := map[string]string{
		"testdata/app/go.mod":          "module example.com/app\n\ngo 1.26\n",
		"testdata/app/app.go":          "package app\n\nfunc App() int { return 1 }\n",
		"testdata/app/nested/go.mod":   "module example.com/nested\n\ngo 1.26\n",
		"testdata/app/nested/child.go": "package nested\n\nconst Value = 1\n",
	}
	t.Run("its nested module is its own project", func(t *testing.T) {
		if testing.Short() {
			t.Skip("completes BUILD through every gate")
		}
		repo, commit := changeIn(t, base, map[string]string{"testdata/app/nested/child.go": "package nested\n\nconst Value =\n"})
		section := declareRepo(filepath.Join(repo.dir, "testdata", "app"), commit)
		stamp, err := completeBuild(t, status.ProjectTypeFeature, "", newSessionDir(t, section))
		if err == nil {
			t.Fatalf("a broken nested module completed BUILD (verified: %s)", stamp)
		}
		wantRejection(t, err, "build failed")
	})
	t.Run("a module under its own testdata is its fixture", func(t *testing.T) {
		withFixture := map[string]string{"testdata/app/testdata/mod/go.mod": "module example.com/fixture\n\ngo 1.26\n"}
		maps.Copy(withFixture, base)
		repo, commit := changeIn(t, withFixture, map[string]string{"testdata/app/testdata/mod/m.go": "package m\n"})
		section := declareRepo(filepath.Join(repo.dir, "testdata", "app"), commit)
		_, stamp, err := checkCodeChange(t, newSessionDir(t, section), feature())
		if err != nil || strings.Contains(stamp, "not built") {
			t.Errorf("got %q, %v; want the fixture counted as the app's", stamp, err)
		}
	})
}

// A rejection describes only the builds that ran: a file no project holds is
// named with what did run, not with what go build ./... would have skipped.
func TestCodeChange_RejectionNamesTheOwningProject(t *testing.T) {
	repo, commit := changeIn(t, map[string]string{
		"client/package.json":  webPackage,
		"client/app.js":        webApp,
		"client/tools/go.mod":  "module example.com/tools\n\ngo 1.26\n",
		"client/tools/tool.go": "package tools\n\nconst Tool = 1\n",
	}, map[string]string{"client/tools/tool.go": "package tools\n\nconst Tool = 2\n", "client/native/lib.c": "int lib(void) { return 1; }\n"})
	_, _, err := checkCodeChange(t, newSessionDir(t, declareRepo(filepath.Join(repo.dir, "client"), commit)), feature())
	wantRejection(t, err, "client/native/lib.c (c++), which no c++ project holds")
	wantRejection(t, err, "go in "+filepath.Join(repo.dir, "client", "tools"))
	if strings.Contains(err.Error(), "tool.go") || strings.Contains(err.Error(), "go build") {
		t.Errorf("error = %v\nwant only the unbuilt file, and no word about go build", err)
	}
}

// innerWithDoctest is a crate with a doctest. The tests gate reads the count
// from the last "test result:" line cargo test prints, the doctests'.
const innerWithDoctest = "/// ```\n/// assert_eq!(inner::inner(), 1);\n/// ```\npub fn inner() -> i32 { 1 }\n\n#[test]\nfn one() {\n    assert_eq!(inner(), 1);\n}\n"

// cargo build and cargo test at Repo build Repo's own crate. A crate below it
// with its own Cargo.toml is its own project, member of a workspace or not,
// and is built with cargo in its own directory.
func TestCanCompletePhase_NestedCrateIsBuiltInItsOwnDirectory(t *testing.T) {
	if testing.Short() {
		t.Skip("runs cargo build and cargo test in temporary crates")
	}
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Skipf("needs cargo: %v", err)
	}
	crate := func(name string) string {
		return "[package]\nname = \"" + name + "\"\nversion = \"0.1.0\"\nedition = \"2021\"\n"
	}
	layouts := map[string]string{
		"an independent crate": crate("outer"),
		"a workspace member":   crate("outer") + "\n[workspace]\nmembers = [\"inner\"]\n",
	}
	for name, root := range layouts {
		t.Run(name, func(t *testing.T) {
			broken := newCrateRepo(t, root, crate("inner"), map[string]string{"inner/src/lib.rs": "pub fn inner() -> i32 {\n"})
			_, err := completeBuild(t, status.ProjectTypeFeature, "", newSessionDir(t, declareRepo(broken.dir, "")))
			wantRejection(t, err, "build failed")

			working := newCrateRepo(t, root, crate("inner"), map[string]string{"inner/src/lib.rs": innerWithDoctest})
			stamp, err := completeBuild(t, status.ProjectTypeFeature, "", newSessionDir(t, declareRepo(working.dir, "")))
			if err != nil {
				t.Fatalf("a working change to the nested crate was rejected: %v", err)
			}
			wantGates(t, stamp, filepath.Join(working.dir, "inner"), "build=passed", "tests=passed", "code-verification=passed")
		})
	}
}

// repoWithChange is a repository whose origin/main commits base and whose
// checked-out branch commits change on top.
func repoWithChange(t *testing.T, base, change map[string]string) fixRepo {
	t.Helper()
	r := fixRepo{dir: canonicalTempDir(t), git: gittest.New(t)}
	r.run(t, "init", "--quiet")
	r.git.HardenRepo(t, r.dir)
	r.commit(t, "start", base)
	r.run(t, "update-ref", "refs/remotes/origin/main", "HEAD")
	r.run(t, "checkout", "--quiet", "-b", "change")
	r.commit(t, "change", change)
	return r
}

// newCrateRepo is a Rust package whose origin/main holds root's Cargo.toml and
// a crate under inner/, and whose branch commits change.
func newCrateRepo(t *testing.T, root, inner string, change map[string]string) fixRepo {
	t.Helper()
	return repoWithChange(t, map[string]string{
		"Cargo.toml":       root,
		"src/lib.rs":       "pub fn outer() -> i32 { 1 }\n",
		".gitignore":       "target/\n",
		"inner/Cargo.toml": inner,
		"inner/src/lib.rs": "pub fn inner() -> i32 { 1 }\n",
	}, change)
}

// A fixture under testdata belongs to the project around the testdata
// directory, whatever its language: a Go module's tests read a JavaScript
// input file, and nothing builds it with npm.
func TestCodeChange_ForeignFixtureBelongsToTheProjectAroundIt(t *testing.T) {
	repo, commit := changeIn(t, map[string]string{"greet/testdata/input.js": "const input = 1;\n"},
		map[string]string{"greet/greet.go": greetAfter, "greet/testdata/input.js": "const input = 2;\n"})
	if _, stamp, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, commit)), feature()); err != nil || strings.Contains(stamp, "not built") {
		t.Errorf("got %q, %v; want the fixture counted as the Go module's", stamp, err)
	}
}

// go build ./... and go test ./... ignore directories whose names begin with
// a dot or an underscore, so a Go file there is never built.
func TestCodeChange_GoIgnoredDirectoriesAreNotBuilt(t *testing.T) {
	for _, dir := range []string{"_tools", ".hidden", "greet/_old"} {
		t.Run(dir, func(t *testing.T) {
			repo, commit := changeIn(t, nil, map[string]string{dir + "/broken.go": "package broken\n\nconst Broken =\n"})
			_, _, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, commit)), feature())
			wantRejection(t, err, dir+"/broken.go (go)")
		})
	}
}

// cgo compiles .cc and .cxx files with their Go package, as it does .c and
// .cpp ones, so a change to one alone is a code change built with Go.
func TestCodeChange_CgoCPlusPlusSourcesAreCode(t *testing.T) {
	for _, name := range []string{"greet/native.cc", "greet/native.cxx"} {
		t.Run(name, func(t *testing.T) {
			repo, commit := changeIn(t, nil, map[string]string{name: "int native() { return 1; }\n"})
			if _, stamp, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, commit)), feature()); err != nil || strings.Contains(stamp, "not built") {
				t.Errorf("got %q, %v; want %s counted as built with its Go package", stamp, err, name)
			}
		})
	}
}

// Code counts as recognised wherever a build BUILD runs reads it, Gate 9's
// included: a C++ project with a Makefile, and a Python project with only a
// pyproject.toml and its sources under src/.
func TestCodeChange_RecognisedWhereGate9Builds(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"C++ with a Makefile":         {"Makefile": "build:\n\tc++ -c native.cc\n", "native.cc": "int native() { return 1; }\n", "native.cxx": "int other() { return 1; }\n"},
		"pyproject with src/ sources": {"pyproject.toml": "[project]\nname = \"pkg\"\n", "src/pkg/mod.py": "VALUE = 1\n"},
	} {
		t.Run(name, func(t *testing.T) {
			repo := repoWithChange(t, map[string]string{"README.md": "# project\n"}, files)
			if _, stamp, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, "")), feature()); err != nil || strings.Contains(stamp, "not built") {
				t.Errorf("got %q, %v; want the project recognised and its files built", stamp, err)
			}
		})
	}
}

// go build ./... does not match packages under vendor/. A vendored package
// that vendor/modules.txt lists is built through the imports that need it;
// one it does not list is never built.
func TestCodeChange_UnimportedVendoredPackageIsNotBuilt(t *testing.T) {
	base := map[string]string{"vendor/modules.txt": "# example.com/dep v1.0.0\n## explicit\nexample.com/dep\n", "vendor/example.com/dep/dep.go": "package dep\n"}
	t.Run("an unlisted package", func(t *testing.T) {
		repo, commit := changeIn(t, base, map[string]string{"vendor/example.com/stray/stray.go": "package stray\n\nconst Stray =\n"})
		_, _, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, commit)), feature())
		wantRejection(t, err, "vendor/example.com/stray/stray.go (go)")
	})
	t.Run("a listed package", func(t *testing.T) {
		repo, commit := changeIn(t, base, map[string]string{"vendor/example.com/dep/dep.go": "package dep\n\nconst Dep = 1\n"})
		if _, stamp, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, commit)), feature()); err != nil || strings.Contains(stamp, "not built") {
			t.Errorf("got %q, %v; want the vendored package counted as built", stamp, err)
		}
	})
	// The go command still ignores a file whose name begins with a dot or an
	// underscore inside a listed package, so a change confined to one is not
	// built.
	for _, name := range []string{"_ignored.go", ".ignored.go"} {
		t.Run("an ignored file in a listed package: "+name, func(t *testing.T) {
			file := "vendor/example.com/dep/" + name
			repo, commit := changeIn(t, base, map[string]string{file: "package dep\n\nconst Ignored =\n"})
			_, _, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, commit)), feature())
			wantRejection(t, err, file+" (go)")
		})
	}
}
