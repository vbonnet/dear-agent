package validator

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// These tests cover a repository whose root is a Go workspace, or nothing,
// with its modules below it. The go command rejects ./... at a root that has
// no go.mod, so BUILD must never run Go there.

// completeIn completes BUILD of the given type for a session whose BUILD
// deliverable holds section, with the go command finding any go.work.
func completeIn(t *testing.T, projectType, section string) (string, error) {
	t.Helper()
	t.Setenv("GOWORK", "")
	return completeBuildInGoEnv(t, projectType, "", newSessionDir(t, section))
}

func wantNoRootBuild(t *testing.T, stamp string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("rejected: %v", err)
	}
	if strings.Contains(stamp, "build=passed") && !strings.Contains(stamp, "sub") {
		t.Errorf("stamp %q: the build passed without naming a module", stamp)
	}
}

func TestCanCompletePhase_WorkspaceRootIsNeverAGoTarget(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in temporary modules")
	}
	t.Run("a go.work fixture under a member's testdata", func(t *testing.T) {
		repo := repoWithChange(t, workspaceRepo(nil), map[string]string{"sub/testdata/bad/go.work": "go 1.26\n\nuse ./missing\n"})
		stamp, err := completeIn(t, status.ProjectTypeFeature, declareRepo(repo.dir, ""))
		wantNoRootBuild(t, stamp, err)
		wantGates(t, stamp, filepath.Join(repo.dir, "sub"))
	})
	t.Run("a removed module and its use line", func(t *testing.T) {
		repo := repoWithChange(t, workspaceRepo(nil), map[string]string{"go.work": "go 1.26\n\nuse (\n\t./sub\n\t./second\n)\n\n// unchanged\n"})
		base := repo.run(t, "rev-parse", "HEAD")
		repo.run(t, "rm", "--quiet", "-r", "second")
		repo.commit(t, "drop second", map[string]string{"go.work": "go 1.26\n\nuse ./sub\n"})
		stamp, err := completeIn(t, status.ProjectTypeRefactor, declareRepo(repo.dir, base))
		wantNoRootBuild(t, stamp, err)
		wantGates(t, stamp, filepath.Join(repo.dir, "sub"))
	})
	t.Run("an infrastructure change to the root Makefile", func(t *testing.T) {
		repo := repoWithChange(t, workspaceRepo(nil), map[string]string{"Makefile": "all:\n\tgo work sync\n"})
		stamp, err := completeIn(t, status.ProjectTypeInfrastructure, declareRepo(repo.dir, ""))
		wantNoRootBuild(t, stamp, err)
		wantGates(t, stamp, "build=skipped (Go workspace root with no go.mod")
	})
	t.Run("a valid no-code waiver", func(t *testing.T) {
		repo := repoWithChange(t, workspaceRepo(nil), map[string]string{"README.md": "# notes\n"})
		t.Setenv("GOWORK", "")
		stamp, err := completeBuildInGoEnv(t, status.ProjectTypeFeature, repo.dir,
			newSessionDir(t, "## Code change\n\n- No code change: this session only reviews the workspace layout and writes findings\n"))
		wantNoRootBuild(t, stamp, err)
		wantGates(t, stamp, "build=skipped (Go workspace root with no go.mod")
	})
	t.Run("a feature that selects no member is rejected plainly", func(t *testing.T) {
		repo := repoWithChange(t, workspaceRepo(nil), map[string]string{"Makefile": "all:\n\tgo work sync\n"})
		_, err := completeIn(t, status.ProjectTypeFeature, declareRepo(repo.dir, ""))
		wantRejection(t, err, "Go workspace root with no go.mod")
	})
}

// A root with no manifest at all, only modules below it: a feature in one of
// them builds that module, and the root's language is not inferred from the
// modules' files.
func TestCanCompletePhase_ManifestlessRootWithNestedModules(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in temporary modules")
	}
	base := map[string]string{"sub/go.mod": subGoMod, "sub/sub.go": subWorking, "sub/sub_test.go": subTest, "README.md": "# repo\n"}
	t.Run("a feature in the nested module", func(t *testing.T) {
		repo := repoWithChange(t, base, map[string]string{"sub/sub.go": subWorking + "\n// changed\n"})
		stamp, err := completeIn(t, status.ProjectTypeFeature, declareRepo(repo.dir, ""))
		if err != nil {
			t.Fatalf("a working nested-module feature was rejected: %v", err)
		}
		wantGates(t, stamp, "build=passed", "tests=passed", "code-verification=passed")
	})
	t.Run("infrastructure in the root Makefile and the module", func(t *testing.T) {
		repo := repoWithChange(t, base, map[string]string{"Makefile": "all:\n\tcd sub && go build ./...\n", "sub/sub.go": subWorking + "\n// changed\n"})
		stamp, err := completeIn(t, status.ProjectTypeInfrastructure, declareRepo(repo.dir, ""))
		if err != nil {
			t.Fatalf("rejected: %v", err)
		}
		wantGates(t, stamp, filepath.Join(repo.dir, "sub"), "code-verification=passed")
	})
}
