package validator

import (
	"os/exec"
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
