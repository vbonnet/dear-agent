package validator

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// These tests cover which directories the build and test gates run in. A Go
// build from a module's root does not build a module nested inside it, with
// or without a go.work, so a change there was never built.

const (
	subBroken  = "package sub\n\nfunc Sub() int { return 1 }\n\nthis is not go\n"
	subWorking = "package sub\n\nfunc Sub() int { return 1 }\n"
	subTest    = "package sub\n\nimport \"testing\"\n\nfunc TestSub(t *testing.T) {\n\tif Sub() != 1 {\n\t\tt.Fatal(Sub())\n\t}\n}\n"
)

// layout is how a repository holds the module example.com/sub under sub/.
type layout int

const (
	nested        layout = iota // inside the root module example.com/root
	workspace                   // and a go.work at the root lists both
	workspaceOnly               // the root is a go.work and no module
)

// newNestedModules is a repository that holds the module example.com/sub
// under sub/, laid out as given. The change branch commits sub.go as given.
func newNestedModules(t *testing.T, how layout, sub string) fixRepo {
	t.Helper()
	r := fixRepo{dir: canonicalTempDir(t), git: gittest.New(t)}
	r.run(t, "init", "--quiet")
	r.git.HardenRepo(t, r.dir)
	files := map[string]string{
		"go.mod":          "module example.com/root\n\ngo 1.26\n",
		"root.go":         "package root\n\nfunc Root() int { return 0 }\n",
		"root_test.go":    "package root\n\nimport \"testing\"\n\nfunc TestRoot(t *testing.T) {\n\tif Root() != 0 {\n\t\tt.Fatal(Root())\n\t}\n}\n",
		"sub/go.mod":      "module example.com/sub\n\ngo 1.26\n",
		"sub/sub.go":      subWorking,
		"sub/sub_test.go": subTest,
	}
	switch how {
	case workspace:
		files["go.work"] = "go 1.26\n\nuse (\n\t.\n\t./sub\n)\n"
	case workspaceOnly:
		files["go.work"] = "go 1.26\n\nuse ./sub\n"
		for _, name := range []string{"go.mod", "root.go", "root_test.go"} {
			delete(files, name)
		}
	}
	r.commit(t, "start", files)
	r.run(t, "update-ref", "refs/remotes/origin/main", "HEAD")
	r.run(t, "checkout", "--quiet", "-b", "change")
	r.commit(t, "change sub", map[string]string{"sub/sub.go": sub + "\n// changed\n"})
	return r
}

func TestCanCompletePhase_BuildsTheNestedModuleThatChanged(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in temporary modules")
	}
	for name, how := range map[string]layout{"nested module": nested, "go.work above it": workspace, "go.work and no root module": workspaceOnly} {
		t.Run(name, func(t *testing.T) {
			gowork := "off"
			if how != nested {
				gowork = "" // the go command finds the repository's go.work
			}
			t.Setenv("GOWORK", gowork)
			broken := newNestedModules(t, how, subBroken)
			_, err := completeBuildInGoEnv(t, status.ProjectTypeFeature, "", newSessionDir(t, declareRepo(broken.dir, "")))
			wantRejection(t, err, "build failed")

			working := newNestedModules(t, how, subWorking)
			stamp, err := completeBuildInGoEnv(t, status.ProjectTypeFeature, "", newSessionDir(t, declareRepo(working.dir, "")))
			if err != nil {
				t.Fatalf("a working change to the nested module was rejected: %v", err)
			}
			sub := filepath.Join(working.dir, "sub")
			// A root module is built beside the nested one, for its consumers.
			built, tested := sub, sub+": 1 test"
			if how != workspaceOnly {
				built, tested = working.dir+"; "+sub, working.dir+": 1 test; "+sub+": 1 test"
			}
			for _, gate := range []string{"build=passed (" + built + ")", "tests=passed (" + tested + ")", "code-verification=passed (" + built + ")"} {
				if !strings.Contains(stamp, gate) {
					t.Errorf("stamp %q lacks %s", stamp, gate)
				}
			}
		})
	}
}

func TestBuildDirs(t *testing.T) {
	root := canonicalTempDir(t)
	for _, dir := range []string{"a/inner/sub", "b/testdata/m", "tools/gen", "crates/c"} {
		mustMkdir(t, filepath.Join(root, dir))
	}
	for _, mod := range []string{"go.mod", "a/inner/sub/go.mod", "b/go.mod", "b/testdata/m/go.mod", "tools/gen/go.mod"} {
		mustWrite(t, filepath.Join(root, mod), "module x\n")
	}
	mustWrite(t, filepath.Join(root, "b", "cgo.go"), "package b\n")
	mustWrite(t, filepath.Join(root, "crates", "c", "Cargo.toml"), "[package]\nname = \"c\"\n")
	tests := []struct {
		name  string
		dir   string // the Repo, relative to root
		files []string
		want  []string // relative to root
	}{
		{name: "the root module", dir: ".", files: []string{"a/inner/x.go"}, want: []string{"."}},
		{name: "a nested module, beside the root module", dir: ".", files: []string{"b/x.go"}, want: []string{".", "b"}},
		{name: "a Repo inside a module stays, as a consumer of its nested module", dir: "tools", files: []string{"tools/gen/x.go"}, want: []string{"tools", "tools/gen"}},
		{name: "a module under testdata is the owning module's fixture", dir: ".", files: []string{"b/testdata/m/go.mod", "b/testdata/m/x.go"}, want: []string{".", "b"}},
		{name: "both, deduplicated", dir: ".", files: []string{"b/x.go", "b/y_test.go", "a/inner/x.go", "tools/gen/go.sum"}, want: []string{".", "b", "tools/gen"}},
		{name: "code no project holds adds nothing", dir: ".", files: []string{"b/x.go", "web/app.ts"}, want: []string{".", "b"}},
		{name: "C beside Go source is its module's", dir: ".", files: []string{"b/helper.c"}, want: []string{".", "b"}},
		{name: "a nested crate is its own project", dir: ".", files: []string{"crates/c/src/lib.rs"}, want: []string{".", "crates/c"}},
		{name: "a Repo inside a module stays beside a nested one", dir: "a", files: []string{"a/inner/x.go", "a/inner/sub/y.go"}, want: []string{"a", "a/inner/sub"}},
		{name: "documentation adds nothing", dir: "tools/gen", files: []string{"tools/gen/x.go", "tools/gen/README.md"}, want: []string{"tools/gen"}},
		{name: "a module above the Repo stays the Repo", dir: "a", files: []string{"a/inner/x.go"}, want: []string{"a"}},
		{name: "no code", dir: ".", files: []string{"README.md"}, want: []string{"."}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var want []string
			for _, dir := range tt.want {
				want = append(want, filepath.Join(root, dir))
			}
			if got := buildDirs(root, filepath.Join(root, tt.dir), tt.files); !slices.Equal(got, want) {
				t.Errorf("buildDirs = %v, want %v", got, want)
			}
		})
	}
}
