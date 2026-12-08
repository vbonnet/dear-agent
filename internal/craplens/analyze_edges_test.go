package craplens

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

// branchyBody is an untested function well over DefaultThreshold at zero
// coverage, shared by the edge-case fixtures below.
const branchyBody = `func Classify(n int, a, b, c, d bool) string {
	if n > 10 && a {
		return "high-a"
	}
	if n > 10 || b {
		return "high-b"
	}
	if n > 5 && c {
		return "mid-c"
	}
	if n > 5 || d {
		return "mid-d"
	}
	switch n {
	case 1:
		return "one"
	case 2:
		return "two"
	}
	return "low"
}
`

// coveredFile and coveredTest give a package one fully covered function, so
// its package-level coverage is known and non-zero.
const coveredFile = "\n// Add is simple and covered.\nfunc Add(a, b int) int {\n\treturn a + b\n}\n"

func coveredTest(pkg string) string {
	return "package " + pkg + "\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"bad\")\n\t}\n}\n"
}

// newEdgeRepo commits base (go.mod plus whatever setupBase writes), branches
// it as "base", applies setupHead, and commits that as HEAD.
func newEdgeRepo(t *testing.T, setupBase, setupHead func(dir string)) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain unavailable")
	}
	dir := t.TempDir()
	gittest.Run(t, dir, "init", "-q", "-b", "main")
	gittest.Run(t, dir, "config", "user.email", "test@example.invalid")
	gittest.Run(t, dir, "config", "user.name", "Test")
	write(t, dir, "go.mod", "module example.test\n\ngo 1.24\n")
	if setupBase != nil {
		setupBase(dir)
	}
	gittest.Run(t, dir, "add", "-A")
	gittest.Run(t, dir, "commit", "-q", "-m", "base")
	gittest.Run(t, dir, "branch", "base")
	setupHead(dir)
	gittest.Run(t, dir, "add", "-A")
	gittest.Run(t, dir, "commit", "-q", "-m", "head")
	return dir
}

func overNames(r Report) []string {
	var out []string
	for _, f := range r.Over {
		out = append(out, f.Name)
	}
	return out
}

// Deleting a branch from an existing function is a behaviour change: the
// function must be found as changed even though no head line was written.
// Deleting a whole function changes no remaining function and must not put
// its package under measurement.
func TestAnalyzeAttributesPureDeletionToContainingFunction(t *testing.T) {
	check := "package guard\n\nimport \"errors\"\n" + coveredFile + `
// Check validates n.
func Check(n int) error {
	if n < 0 {
		return errors.New("negative")
	}
	if n > 100 {
		return errors.New("too big")
	}
	return nil
}
`
	other := "package other\n\n// Gone is deleted whole by the diff.\nfunc Gone() int {\n\treturn 1\n}\n\n// Kept stays.\nfunc Kept() int {\n\treturn 2\n}\n"
	repo := newEdgeRepo(t, func(dir string) {
		write(t, dir, "guard/guard.go", check)
		write(t, dir, "guard/guard_test.go", coveredTest("guard"))
		write(t, dir, "other/other.go", other)
	}, func(dir string) {
		write(t, dir, "guard/guard.go", "package guard\n\nimport \"errors\"\n"+coveredFile+`
// Check validates n.
func Check(n int) error {
	if n < 0 {
		return errors.New("negative")
	}
	return nil
}
`)
		write(t, dir, "other/other.go", "package other\n\n// Kept stays.\nfunc Kept() int {\n\treturn 2\n}\n")
	})

	report, err := Analyze(t.Context(), repo, "base", "HEAD", DefaultThreshold)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if report.Changed != 1 || report.Scored != 1 {
		t.Errorf("changed = %d, scored = %d, want Check alone found and scored after a branch was deleted from it", report.Changed, report.Scored)
	}
	for _, p := range report.Untested {
		if p.ImportPath == "other" {
			t.Error("deleting a whole function must not report its package as untested")
		}
	}
	if slices.Contains(report.Unknown, "other") {
		t.Error("deleting a whole function must not put its package under measurement")
	}
}

// A //line directive makes the profile record the file's blocks under a
// logical name and line, so they never match the physical path. An untested
// branchy function there must be unmeasured, never read as fully covered.
func TestAnalyzeReportsLineDirectiveFunctionsAsUnmeasured(t *testing.T) {
	repo := newEdgeRepo(t, nil, func(dir string) {
		write(t, dir, "lined/add.go", "package lined\n"+coveredFile)
		write(t, dir, "lined/add_test.go", coveredTest("lined"))
		write(t, dir, "lined/remap.go", "package lined\n\n//line fake.go:100\n"+branchyBody)
	})

	report, err := Analyze(t.Context(), repo, "base", "HEAD", DefaultThreshold)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if report.Unmeasured != 1 {
		t.Errorf("unmeasured = %d, want 1 (Classify sits under a //line directive); over = %v", report.Unmeasured, overNames(report))
	}
	if report.Scored != 1 {
		t.Errorf("scored = %d, want only Add scored", report.Scored)
	}
}

// git show on a symlink returns the link's target name, not the source the
// toolchain compiles through it, so the package must be reported unmeasured
// instead of as a clean measured verdict.
func TestAnalyzeReportsSymlinkedPackageAsUnknown(t *testing.T) {
	repo := newEdgeRepo(t, func(dir string) {
		write(t, dir, "linked/add.go", "package linked\n"+coveredFile)
		write(t, dir, "linked/add_test.go", coveredTest("linked"))
	}, func(dir string) {
		write(t, dir, "templates/branchy.src", "package linked\n\n"+branchyBody)
		if err := os.Symlink(filepath.Join("..", "templates", "branchy.src"), filepath.Join(dir, "linked", "alias.go")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	})

	report, err := Analyze(t.Context(), repo, "base", "HEAD", DefaultThreshold)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if !slices.Contains(report.Unknown, "linked") {
		t.Errorf("unknown = %v, want linked reported unmeasured for its symlinked source", report.Unknown)
	}
}

// A test that rewrites go.mod must not change the module path parseProfile
// trusts: the profile was compiled under the original one.
func TestAnalyzeSnapshotsModulePathBeforeRunningTests(t *testing.T) {
	repo := newEdgeRepo(t, nil, func(dir string) {
		write(t, dir, "modedit/modedit.go", "package modedit\n"+coveredFile+"\n"+branchyBody)
		write(t, dir, "modedit/modedit_test.go", `package modedit

import (
	"os"
	"testing"
)

func TestAddAndEditModule(t *testing.T) {
	if Add(1, 2) != 3 {
		t.Fatal("bad")
	}
	if err := os.WriteFile("../go.mod", []byte("module other.test\n\ngo 1.24\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}
`)
	})

	report, err := Analyze(t.Context(), repo, "base", "HEAD", DefaultThreshold)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if got := overNames(report); !slices.Contains(got, "Classify") {
		t.Errorf("over = %v, want the untested Classify flagged even though a test rewrote go.mod", got)
	}
}
