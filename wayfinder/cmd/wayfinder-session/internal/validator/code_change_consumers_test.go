package validator

import (
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// These tests cover what BUILD builds besides the changed projects: the
// repository's own project when it consumes them, and what is left after a
// workspace file is removed or broken.

// A root crate that depends on a changed nested crate is built too, so an
// API change in the nested crate that breaks the root fails BUILD.
func TestCanCompletePhase_KeepsTheRootCratesConsumers(t *testing.T) {
	if testing.Short() {
		t.Skip("runs cargo build in temporary crates")
	}
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Skipf("needs cargo: %v", err)
	}
	root := "[package]\nname = \"outer\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\ninner = { path = \"inner\" }\n"
	repo := repoWithChange(t, map[string]string{
		"Cargo.toml": root, ".gitignore": "target/\n", "src/lib.rs": "pub fn outer() -> i32 { inner::inner() }\n",
		"inner/Cargo.toml": "[package]\nname = \"inner\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
		"inner/src/lib.rs": innerWithDoctest,
	}, map[string]string{"inner/src/lib.rs": "/// ```\n/// assert_eq!(inner::inner(1), 1);\n/// ```\npub fn inner(n: i32) -> i32 { n }\n\n#[test]\nfn one() {\n    assert_eq!(inner(1), 1);\n}\n"})
	_, err := completeBuild(t, status.ProjectTypeFeature, "", newSessionDir(t, declareRepo(repo.dir, "")))
	wantRejection(t, err, "build failed")
}

// Deleting go.work leaves the root module, which builds without it.
func TestCanCompletePhase_RemovedWorkspaceIsBuiltByWhatRemains(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in temporary modules")
	}
	repo := repoWithChange(t, map[string]string{
		"go.mod": "module example.com/root\n\ngo 1.26\n", "root.go": "package root\n\nfunc Root() int { return 1 }\n", "root_test.go": rootUsesTest,
		"go.work": "go 1.26\n\nuse .\n",
	}, map[string]string{"root.go": "package root\n\n// Root is one.\nfunc Root() int { return 1 }\n"})
	repo.run(t, "rm", "--quiet", "go.work")
	repo.run(t, "commit", "--quiet", "-m", "drop the workspace")
	stamp, err := buildIn(t, repo, ".", "", status.ProjectTypeFeature)
	if err != nil {
		t.Fatalf("removing go.work beside a working module was rejected: %v", err)
	}
	wantGates(t, stamp, "build=passed", "tests=passed")
}

// A go.work the go command cannot parse is not read as one that leaves the
// module out: the build runs, and fails on it.
func TestCanCompletePhase_BrokenWorkspaceIsBuilt(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build in a temporary module")
	}
	repo := repoWithChange(t, map[string]string{
		"go.mod": "module example.com/root\n\ngo 1.26\n", "root.go": "package root\n\nfunc Root() int { return 1 }\n", "root_test.go": rootUsesTest,
	}, map[string]string{"go.work": "go 1.26\n\nuse (\n"})
	_, err := buildIn(t, repo, ".", "", status.ProjectTypeInfrastructure)
	wantRejection(t, err, "build failed")
}

// A Repo inside a module that uses a changed nested module through the
// ancestor's replace directive is built too, though only the nested module
// changed.
func TestCanCompletePhase_KeepsARepoInsideAModuleAsConsumer(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in temporary modules")
	}
	repo := repoWithChange(t, map[string]string{
		"go.mod":           "module example.com/root\n\ngo 1.26\n\nrequire example.com/sub v0.0.0\n\nreplace example.com/sub => ./pkg/sub\n",
		"pkg/item.go":      "package pkg\n\nimport \"example.com/sub\"\n\nfunc Item() int { return sub.Sub() }\n",
		"pkg/item_test.go": "package pkg\n\nimport \"testing\"\n\nfunc TestItem(t *testing.T) {\n\tif Item() != 1 {\n\t\tt.Fatal(Item())\n\t}\n}\n",
		"pkg/sub/go.mod":   subGoMod, "pkg/sub/sub.go": subWorking, "pkg/sub/sub_test.go": subTest,
	}, map[string]string{"pkg/sub/sub.go": subChangedSig, "pkg/sub/sub_test.go": subChangedSigTest})
	_, err := buildIn(t, repo, "pkg", "off", status.ProjectTypeFeature)
	wantRejection(t, err, "build failed")
}

// Deleting go.work.sum beside a go.work that stays is built by the members
// that go.work uses.
func TestCanCompletePhase_RemovedWorkspaceSumIsBuiltByTheMembers(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in temporary modules")
	}
	repo := repoWithChange(t, workspaceRepo(map[string]string{"go.work.sum": ""}), map[string]string{"README.md": "# workspace\n"})
	repo.run(t, "rm", "--quiet", "go.work.sum")
	repo.run(t, "commit", "--quiet", "-m", "drop the checksum file")
	stamp, err := buildIn(t, repo, ".", "", status.ProjectTypeFeature)
	if err != nil {
		t.Fatalf("removing go.work.sum was rejected: %v", err)
	}
	wantGates(t, stamp, "build=passed", "tests=passed")
}

// A changed Makefile is built where it is a project's manifest: a C++ root
// beside a nested Go module runs its own build too.
func TestBuildDirs_MakefileSelectsItsProject(t *testing.T) {
	root := canonicalTempDir(t)
	for name, content := range map[string]string{"Makefile": "build:\n\tc++ -c a.cpp\n", "a.cpp": "int a() { return 1; }\n", "sub/go.mod": subGoMod, "sub/sub.go": subWorking} {
		mustMkdir(t, filepath.Dir(filepath.Join(root, name)))
		mustWrite(t, filepath.Join(root, name), content)
	}
	got := buildDirs(root, root, []string{"Makefile", "sub/sub.go"})
	if want := []string{root, filepath.Join(root, "sub")}; !slices.Equal(got, want) {
		t.Errorf("buildDirs = %v, want %v", got, want)
	}
}
