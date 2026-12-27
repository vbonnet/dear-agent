package validator

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// These tests cover how BUILD picks where to build from each changed file's
// owning project, the nearest directory with a manifest for its language: in
// that project, or in Repo when Repo is inside it, with an active go.work
// deciding which Go modules the go command can build.

// buildIn completes BUILD of the given type for repo's change, with Repo set
// to the directory dir inside it and GOWORK as given.
func buildIn(t *testing.T, repo fixRepo, dir, gowork, projectType string) (string, error) {
	t.Helper()
	t.Setenv("GOWORK", gowork)
	return completeBuildInGoEnv(t, projectType, "", newSessionDir(t, declareRepo(filepath.Join(repo.dir, dir), "")))
}

// A Repo inside a module is built where it is, beside a nested module the
// change also touches: a broken package in Repo fails BUILD.
func TestCanCompletePhase_RepoInsideAModuleStaysATarget(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in temporary modules")
	}
	base := map[string]string{
		"go.mod": "module example.com/root\n\ngo 1.26\n", "pkg/item.go": "package pkg\n\nfunc Item() int { return 1 }\n",
		"pkg/item_test.go": "package pkg\n\nimport \"testing\"\n\nfunc TestItem(t *testing.T) {\n\tif Item() != 1 {\n\t\tt.Fatal(Item())\n\t}\n}\n",
		"pkg/sub/go.mod":   subGoMod, "pkg/sub/sub.go": subWorking, "pkg/sub/sub_test.go": subTest,
	}
	repo := repoWithChange(t, base, map[string]string{
		"pkg/item.go":    "package pkg\n\nfunc Item() int { return 1 \n",
		"pkg/sub/sub.go": subWorking + "\n// changed\n",
	})
	_, err := buildIn(t, repo, "pkg", "off", status.ProjectTypeFeature)
	wantRejection(t, err, "build failed")
}

// A C file beside cgo Go source in a nested module is that module's Go: the
// module is built, and a broken C file fails BUILD.
func TestCanCompletePhase_NestedCgoIsBuiltWithItsModule(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build with cgo in temporary modules")
	}
	if _, err := exec.LookPath("cc"); err != nil {
		t.Skipf("needs a C compiler for cgo: %v", err)
	}
	t.Setenv("CGO_ENABLED", "1")
	base := map[string]string{
		"go.mod": "module example.com/root\n\ngo 1.26\n", "root.go": "package root\n\nfunc Root() int { return 1 }\n", "root_test.go": rootUsesTest,
		"sub/go.mod":      subGoMod,
		"sub/sub.go":      "package sub\n\n// int helper(void);\nimport \"C\"\n\nfunc Sub() int { return int(C.helper()) }\n",
		"sub/helper.c":    "int helper(void) { return 1; }\n",
		"sub/sub_test.go": subTest,
	}
	repo := repoWithChange(t, base, map[string]string{
		"root.go":      "package root\n\n// Root is one.\nfunc Root() int { return 1 }\n",
		"sub/helper.c": "int helper(void) { return 1 }\n",
	})
	_, err := buildIn(t, repo, ".", "off", status.ProjectTypeFeature)
	wantRejection(t, err, "build failed")
}

// A go.work below a module is the go command's workspace there: a directory
// in it that no module it uses holds is no Go target, so BUILD does not run go
// build ./... in it.
func TestCanCompletePhase_ActiveWorkspaceDecidesTheModule(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in temporary modules")
	}
	base := map[string]string{
		"go.mod": "module example.com/root\n\ngo 1.26\n", "root.go": "package root\n",
		"work/go.work": "go 1.26\n\nuse ./sub\n", "work/sub/go.mod": subGoMod, "work/sub/sub.go": subWorking, "work/sub/sub_test.go": subTest,
	}
	repo := repoWithChange(t, base, map[string]string{"work/Makefile": "all:\n\tgo work sync\n"})
	stamp, err := buildIn(t, repo, "work", "", status.ProjectTypeInfrastructure)
	if err != nil {
		t.Fatalf("an infrastructure change in a workspace below a module was rejected: %v", err)
	}
	wantGates(t, stamp, "build=skipped (Go workspace root with no go.mod")
}

// A go.work at the root that leaves the root module out is the workspace the
// go command reads, whether GOWORK is unset or auto: a change to the nested
// module it uses builds that module alone, not the excluded root.
func TestCanCompletePhase_WorkspaceDiscoveryLeavesOutAnUnusedRoot(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in temporary modules")
	}
	base := map[string]string{
		"go.mod": "module example.com/root\n\ngo 1.26\n", "root.go": "package root\n",
		"go.work": "go 1.26\n\nuse ./sub\n", "sub/go.mod": subGoMod, "sub/sub.go": subWorking, "sub/sub_test.go": subTest,
	}
	for _, gowork := range []string{"", "auto"} {
		t.Run("GOWORK="+gowork, func(t *testing.T) {
			repo := repoWithChange(t, base, map[string]string{"sub/sub.go": subWorking + "\n// changed\n"})
			stamp, err := buildIn(t, repo, ".", gowork, status.ProjectTypeFeature)
			if err != nil {
				t.Fatalf("a working change to the workspace's module was rejected: %v", err)
			}
			wantGates(t, stamp, "build=passed ("+filepath.Join(repo.dir, "sub")+")")
		})
	}
}
