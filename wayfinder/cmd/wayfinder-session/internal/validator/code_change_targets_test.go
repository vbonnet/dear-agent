package validator

import (
	"maps"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// These tests cover which directories BUILD builds for a change in a
// repository of several Go modules or toolchains, and that each runs its own
// toolchain. Each completes BUILD through CanCompletePhase on a real temporary
// repository whose origin/main holds base and whose branch commits change.

const (
	rootUsesSub  = "package root\n\nimport \"example.com/sub\"\n\nfunc Root() int { return sub.Sub() }\n"
	rootUsesTest = "package root\n\nimport \"testing\"\n\nfunc TestRoot(t *testing.T) {\n\tif Root() != 1 {\n\t\tt.Fatal(Root())\n\t}\n}\n"
	secondModule = "package second\n\nfunc Second() int { return 2 }\n"
	secondTest   = "package second\n\nimport \"testing\"\n\nfunc TestSecond(t *testing.T) {\n\tif Second() != 2 {\n\t\tt.Fatal(Second())\n\t}\n}\n"
	appJS        = "const greeting = 'hello';\n"
	appPackage   = `{"name": "app", "version": "1.0.0", "scripts": {"build": "node -e \"require('fs').mkdirSync('dist', {recursive: true})\"", "test": "node --test --test-reporter=./marks.cjs app.test.cjs"}}` + "\n"
	appModule    = "module.exports.greeting = 'hello';\n"
	// appMarks reports each node:test result as a ✓ or ✗ line, which the
	// tests gate counts whether it reads runner summaries or per-test marks.
	appMarks          = "module.exports = async function* marks(source) {\n  for await (const event of source) {\n    if (event.type === 'test:pass') yield `✓ ${event.data.name}\\n`;\n    if (event.type === 'test:fail') yield `✗ ${event.data.name}\\n`;\n  }\n};\n"
	appModuleTest     = "const test = require('node:test');\nconst assert = require('node:assert/strict');\nconst { greeting } = require('./app.js');\n\ntest('the greeting is a word', () => {\n  assert.match(greeting, /^\\w+$/);\n});\n"
	appGitignore      = "dist/\nnode_modules/\n"
	subGoMod          = "module example.com/sub\n\ngo 1.26\n"
	rootGoModSub      = "module example.com/root\n\ngo 1.26\n\nrequire example.com/sub v0.0.0\n\nreplace example.com/sub => ./sub\n"
	cFile             = "int f(void) { return 1; }\n"
	subChangedSig     = "package sub\n\nfunc Sub(n int) int { return n }\n"
	subChangedSigTest = "package sub\n\nimport \"testing\"\n\nfunc TestSub(t *testing.T) {\n\tif Sub(1) != 1 {\n\t\tt.Fatal(Sub(1))\n\t}\n}\n"
)

// buildChange completes a feature BUILD for repo with GOWORK as given.
func buildChange(t *testing.T, repo fixRepo, gowork string) (string, error) {
	t.Helper()
	t.Setenv("GOWORK", gowork)
	return completeBuildInGoEnv(t, status.ProjectTypeFeature, "", newSessionDir(t, declareRepo(repo.dir, "")))
}

func wantGates(t *testing.T, stamp string, gates ...string) {
	t.Helper()
	for _, gate := range gates {
		if !strings.Contains(stamp, gate) {
			t.Errorf("stamp %q lacks %s", stamp, gate)
		}
	}
}

func skipWithoutNPM(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"node", "npm"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("needs %s to build the JavaScript application: %v", tool, err)
		}
	}
}

// Gate 9 runs each directory's own toolchain: a JavaScript application at the
// root does not send npm into a nested Go module, and unrelated C files at the
// root do not send make there.
func TestCanCompletePhase_EachBuildDirectoryRunsItsOwnToolchain(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in temporary modules")
	}
	sub := map[string]string{"sub/go.mod": subGoMod, "sub/sub.go": subWorking, "sub/sub_test.go": subTest}
	t.Run("javascript at the root", func(t *testing.T) {
		base := map[string]string{"package.json": appPackage, ".gitignore": appGitignore}
		for _, name := range []string{"a.js", "b.js", "c.js", "d.js", "e.js"} {
			base[name] = appJS
		}
		maps.Copy(base, sub)
		repo := repoWithChange(t, base, map[string]string{"sub/sub.go": subWorking + "\n// changed\n"})
		stamp, err := buildChange(t, repo, "off")
		if err != nil {
			t.Fatalf("a working change to the Go module was rejected: %v", err)
		}
		wantGates(t, stamp, "code-verification=passed")
	})
	t.Run("C files in the root module", func(t *testing.T) {
		base := map[string]string{"go.mod": "module example.com/root\n\ngo 1.26\n", "root.go": "package root\n"}
		for _, name := range []string{"a.c", "b.c", "c.c", "d.c", "e.c", "f.c"} {
			base["native/"+name] = cFile
		}
		maps.Copy(base, sub)
		repo := repoWithChange(t, base, map[string]string{"sub/sub.go": subWorking + "\n// changed\n"})
		stamp, err := buildChange(t, repo, "off")
		if err != nil {
			t.Fatalf("a working change to the Go module was rejected: %v", err)
		}
		wantGates(t, stamp, "code-verification=passed")
	})
}

// A root module that uses a nested module through a replace directive is
// built too, so a change to the nested module's exported API that breaks the
// root is caught.
func TestCanCompletePhase_KeepsTheRootModulesConsumers(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in temporary modules")
	}
	repo := repoWithChange(t, map[string]string{
		"go.mod": rootGoModSub, "root.go": rootUsesSub, "root_test.go": rootUsesTest,
		"sub/go.mod": subGoMod, "sub/sub.go": subWorking, "sub/sub_test.go": subTest,
	}, map[string]string{"sub/sub.go": subChangedSig, "sub/sub_test.go": subChangedSigTest})
	_, err := buildChange(t, repo, "off")
	wantRejection(t, err, "build failed")
}

// A module under testdata is a fixture the owning module's tests read, which
// the go command ignores; BUILD does not build it on its own.
func TestCanCompletePhase_TestdataModulesAreFixtures(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in temporary modules")
	}
	root := map[string]string{
		"go.mod": "module example.com/root\n\ngo 1.26\n", "root.go": "package root\n\nfunc Root() int { return 1 }\n", "root_test.go": rootUsesTest,
	}
	fixture := map[string]string{
		"testdata/broken/go.mod":   "module example.com/broken\n\ngo 1.26\n",
		"testdata/broken/input.go": "package broken\n\nthis is not go on purpose\n",
	}
	t.Run("a changed fixture module", func(t *testing.T) {
		repo := repoWithChange(t, root, mergeFiles(fixture, map[string]string{
			"root.go": "package root\n\n// Root is one.\nfunc Root() int { return 1 }\n",
		}))
		stamp, err := buildChange(t, repo, "off")
		if err != nil {
			t.Fatalf("a fixture module was built as a target: %v", err)
		}
		wantGates(t, stamp, "build=passed", "tests=passed")
	})
	// A build script no one language owns, such as a Makefile, is a fixture
	// too when it sits under testdata: it belongs to the project around it.
	t.Run("a changed Makefile in a fixture module", func(t *testing.T) {
		repo := repoWithChange(t, mergeFiles(root, fixture), map[string]string{"testdata/broken/Makefile": "all:\n\tgo build ./...\n"})
		stamp, err := buildChange(t, repo, "off")
		if err != nil {
			t.Fatalf("a fixture module was built as a target: %v", err)
		}
		wantGates(t, stamp, "build=passed;", "tests=passed")
		if strings.Contains(stamp, "testdata") {
			t.Errorf("stamp %q: the fixture was built", stamp)
		}
	})
}

// mergeFiles returns the files of a and b in one map, b's winning.
func mergeFiles(a, b map[string]string) map[string]string {
	merged := maps.Clone(a)
	maps.Copy(merged, b)
	return merged
}

// A root package.json beside a go.work that lists nested modules is still a
// JavaScript application: a change to it builds with npm, not Go.
func TestCanCompletePhase_RootApplicationBesideAGoWorkspace(t *testing.T) {
	if testing.Short() {
		t.Skip("runs npm in a temporary application")
	}
	skipWithoutNPM(t)
	base := map[string]string{
		"package.json": appPackage, ".gitignore": appGitignore, "app.js": appModule, "app.test.cjs": appModuleTest, "marks.cjs": appMarks,
		"go.work":    "go 1.26\n\nuse ./sub\n",
		"sub/go.mod": subGoMod, "sub/sub.go": subWorking, "sub/sub_test.go": subTest,
	}
	repo := repoWithChange(t, base, map[string]string{"app.js": "module.exports.greeting = 'howdy';\n"})
	stamp, err := buildChange(t, repo, "")
	if err != nil {
		t.Fatalf("a working JavaScript change was rejected: %v", err)
	}
	wantGates(t, stamp, "build=passed", "tests=passed", "code-verification=passed")

	broken := repoWithChange(t, base, map[string]string{"app.js": "module.exports.greeting = '';\n"})
	if stamp, err := buildChange(t, broken, ""); err == nil {
		t.Fatalf("a JavaScript change that fails its test completed BUILD (verified: %s)", stamp)
	}
}

// A change to go.work builds the modules it lists, with or without a module
// at the root, never a root that is only a workspace.
func TestCanCompletePhase_GoWorkChangesBuildItsMembers(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in temporary modules")
	}
	for name, rootModule := range map[string]bool{"no root module": false, "a root module": true} {
		t.Run(name, func(t *testing.T) {
			base := map[string]string{"go.work": "go 1.26\n\nuse ./sub\n", "sub/go.mod": subGoMod, "sub/sub.go": subWorking, "sub/sub_test.go": subTest}
			change := map[string]string{
				"go.work":          "go 1.26\n\nuse (\n\t./sub\n\t./second\n)\n",
				"sub/sub.go":       subWorking + "\n// changed\n",
				"second/go.mod":    "module example.com/second\n\ngo 1.26\n",
				"second/second.go": secondModule, "second/second_test.go": secondTest,
			}
			want := []string{"second", "sub"}
			if rootModule {
				base["go.mod"] = "module example.com/root\n\ngo 1.26\n"
				base["root.go"] = "package root\n\nfunc Root() int { return 1 }\n"
				base["root_test.go"] = rootUsesTest
				base["go.work"] = "go 1.26\n\nuse (\n\t.\n\t./sub\n)\n"
				change["go.work"] = "go 1.26\n\nuse (\n\t.\n\t./sub\n\t./second\n)\n"
				want = append([]string{"."}, want...)
			}
			repo := repoWithChange(t, base, change)
			stamp, err := buildChange(t, repo, "")
			if err != nil {
				t.Fatalf("a working workspace change was rejected: %v", err)
			}
			for _, dir := range want {
				if !strings.Contains(stamp, filepath.Join(repo.dir, dir)) {
					t.Errorf("stamp %q does not name %s as built", stamp, dir)
				}
			}
		})
	}
}

// workspaceRepo is a repository whose root holds only a go.work that uses sub
// and second, both modules with passing tests, plus extra.
func workspaceRepo(extra map[string]string) map[string]string {
	files := map[string]string{
		"go.work":    "go 1.26\n\nuse (\n\t./sub\n\t./second\n)\n",
		"sub/go.mod": subGoMod, "sub/sub.go": subWorking, "sub/sub_test.go": subTest,
		"second/go.mod": "module example.com/second\n\ngo 1.26\n", "second/second.go": secondModule, "second/second_test.go": secondTest,
	}
	maps.Copy(files, extra)
	return files
}

// A change to go.work alone is built by the members it selects: each one's go
// command reads the workspace file.
func TestCanCompletePhase_OnlyGoWorkChanged(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in temporary modules")
	}
	base := workspaceRepo(nil)
	base["go.work"] = "go 1.26\n\nuse ./sub\n"
	for name, change := range map[string]map[string]string{
		"go.work":     {"go.work": workspaceRepo(nil)["go.work"]},
		"go.work.sum": {"go.work.sum": ""},
	} {
		t.Run(name, func(t *testing.T) {
			repo := repoWithChange(t, base, change)
			stamp, err := buildChange(t, repo, "")
			if err != nil {
				t.Fatalf("a working go.work change was rejected: %v", err)
			}
			if strings.Contains(stamp, "not built") {
				t.Errorf("stamp %q names the workspace file as not built", stamp)
			}
			wantGates(t, stamp, filepath.Join(repo.dir, "sub"), "build=passed", "tests=passed", "code-verification=passed")
		})
	}
}

// A cached pass stands for the directories it built: the same commit with a
// change that selects other modules, as another Base can, is verified again.
func TestGate9_CacheIsBoundToTheBuildDirectories(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in a temporary module")
	}
	t.Setenv("GOWORK", "off")
	repo := newFixtureRepo(t, map[string]string{"a": "hello", "b": "howdy"})
	session := newSessionDir(t, "")
	verify := func(pkg string) error {
		return validateCodeDeliverables(status.PhaseV2Build, session, codeTarget{dir: repo.dir, builds: []string{filepath.Join(repo.dir, pkg)}}, &GateLedger{})
	}
	if err := verify("a"); err != nil {
		t.Fatalf("a: %v", err)
	}
	wantRejection(t, verify("b"), "Test Hygiene")
}

// A cached pass repeats where Gate 9 ran and why it skipped a directory, as
// the run it stands for recorded them.
func TestGate9_CachedPassNamesItsDirectories(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in a temporary module")
	}
	t.Setenv("GOWORK", "off")
	repo := newFixtureRepo(t, map[string]string{"a": "hello"})
	repo.commit(t, "docs", map[string]string{"docs/README.md": "# docs\n"})
	session := newSessionDir(t, "")
	a, docs := filepath.Join(repo.dir, "a"), filepath.Join(repo.dir, "docs")
	code := codeTarget{dir: repo.dir, builds: []string{a, docs}}
	var stamps []string
	for range 2 {
		ledger := &GateLedger{}
		if err := validateCodeDeliverables(status.PhaseV2Build, session, code, ledger); err != nil {
			t.Fatal(err)
		}
		stamps = append(stamps, ledger.Stamp())
	}
	want := a + "; " + docs + " skipped: no code files"
	if !strings.Contains(stamps[0], "code-verification=passed ("+want+")") {
		t.Errorf("first stamp = %q, want it to name %s", stamps[0], want)
	}
	if !strings.Contains(stamps[1], "code-verification=passed (cached; "+want+")") {
		t.Errorf("cached stamp = %q, want it to repeat %s", stamps[1], want)
	}
}

// Each build directory's result is recorded on its own, so a directory whose
// tests did not run, or that has none, is not hidden behind a sibling's pass.
func TestValidateCompilation_RecordsEachDirectory(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in temporary modules")
	}
	t.Setenv("GOWORK", "off")
	root := canonicalTempDir(t)
	for name, content := range map[string]string{
		"go.mod": "module example.com/root\n\ngo 1.26\n", "root.go": "package root\n",
		"sub/go.mod": subGoMod, "sub/sub.go": subWorking, "sub/sub_test.go": subTest,
		"docs/README.md": "# docs\n",
	} {
		mustMkdir(t, filepath.Dir(filepath.Join(root, name)))
		mustWrite(t, filepath.Join(root, name), content)
	}
	ledger := &GateLedger{}
	code := codeTarget{dir: root, builds: []string{root, filepath.Join(root, "docs"), filepath.Join(root, "sub")}}
	if err := validateCompilation(code, status.PhaseV2Build, ledger); err != nil {
		t.Fatal(err)
	}
	docs, sub := filepath.Join(root, "docs"), filepath.Join(root, "sub")
	wantGates(t, ledger.Stamp(),
		"build=passed ("+root+"; "+docs+" skipped: no recognized project language; "+sub+")",
		"tests=passed ("+root+": 0 tests; "+docs+" skipped: no recognized project language; "+sub+": 1 test)")
}
