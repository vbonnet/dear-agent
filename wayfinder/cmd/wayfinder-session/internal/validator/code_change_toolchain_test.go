package validator

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// These tests cover changed code that no toolchain BUILD runs can check. A
// Go module with a JavaScript package inside it builds and tests Go alone, so
// a change to the JavaScript used to pass every gate unbuilt.

const (
	webPackage = `{"name": "web", "version": "1.0.0", "scripts": {"build": "node --check app.js", "test": "node --check app.js"}}` + "\n"
	webApp     = "const greeting = 'hello';\n"
)

// changeBeside is a Go module whose base also holds a JavaScript package
// under web/, and whose change commits files. It returns the repository and
// the Code change section that names its base.
func changeBeside(t *testing.T, files map[string]string) (fixRepo, string) {
	t.Helper()
	repo := onMain(t)
	repo.commit(t, "web app", map[string]string{"web/package.json": webPackage, "web/app.js": webApp})
	base := repo.run(t, "rev-parse", "HEAD")
	repo.commit(t, "change", files)
	return repo, declareRepo(repo.dir, base)
}

func TestCodeChange_CodeNoToolchainChecks(t *testing.T) {
	tests := []struct {
		name     string
		files    map[string]string
		language string
	}{
		{name: "C outside any Go package", files: map[string]string{"native/lib.c": "int lib(void) { return 1; }\n"}, language: "c++"},
		{name: "a Gradle Kotlin build", files: map[string]string{"android/build.gradle.kts": "plugins {}\n"}, language: "java"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, section := changeBeside(t, tt.files)
			_, _, err := checkCodeChange(t, newSessionDir(t, section), feature())
			wantRejection(t, err, "BUILD can't verify the "+tt.language+" changes")
		})
	}
	t.Run("infrastructure records them as not built", func(t *testing.T) {
		_, section := changeBeside(t, map[string]string{"native/lib.c": "int lib(void) { return 1; }\n"})
		infrastructure := &status.StatusV2{ProjectType: status.ProjectTypeInfrastructure}
		_, stamp, err := checkCodeChange(t, newSessionDir(t, section), infrastructure)
		if err != nil {
			t.Fatalf("rejected: %v", err)
		}
		if !strings.Contains(stamp, "not built or tested: native/lib.c (c++)") {
			t.Errorf("stamp = %q, want the C file named as not built", stamp)
		}
	})
	t.Run("beside Go that is built, it still blocks", func(t *testing.T) {
		repo, section := changeBeside(t, map[string]string{"greet/greet.go": greetAfter, "native/lib.c": "int lib(void) { return 1; }\n"})
		_, _, err := checkCodeChange(t, newSessionDir(t, section), feature())
		wantRejection(t, err, "native/lib.c (c++), which no c++ project holds")
		wantRejection(t, err, "BUILD builds and tests go in "+repo.dir)
	})
	for name, tt := range map[string]struct {
		files   map[string]string
		project string
	}{
		"javascript beside a Go module is built in its package": {files: map[string]string{"web/app.js": webApp + "// changed\n"}, project: "web"},
		"a pyproject Python tool is built in its project":       {files: map[string]string{"tools/pyproject.toml": "[project]\nname = \"gen\"\n", "tools/gen.py": "print('gen')\n"}, project: "tools"},
	} {
		t.Run(name, func(t *testing.T) {
			_, section := changeBeside(t, tt.files)
			ledger := &GateLedger{}
			code, err := validateCodeChange(newSessionDir(t, section), status.PhaseV2Build, feature(), ledger)
			if err != nil {
				t.Fatalf("rejected: %v", err)
			}
			if project := filepath.Join(code.dir, tt.project); !slices.Contains(code.builds, project) {
				t.Errorf("builds %v, want %s among them", code.builds, project)
			}
		})
	}
	t.Run("C in a Go package is built by cgo", func(t *testing.T) {
		_, section := changeBeside(t, map[string]string{"greet/greet.c": "int greet(void) { return 1; }\n"})
		_, stamp, err := checkCodeChange(t, newSessionDir(t, section), feature())
		if err != nil || strings.Contains(stamp, "not built") {
			t.Errorf("got %q, %v; want the C file counted as built with its Go package", stamp, err)
		}
	})
	t.Run("a Makefile is no language's", func(t *testing.T) {
		_, section := changeBeside(t, map[string]string{"Makefile": "all:\n\tgo build ./...\n"})
		_, stamp, err := checkCodeChange(t, newSessionDir(t, section), feature())
		if err != nil || strings.Contains(stamp, "not built") {
			t.Errorf("got %q, %v; want a Makefile change accepted as a build input", stamp, err)
		}
	})
}

// The defect as reported: only the JavaScript changed, and BUILD ran Go's
// build and tests and recorded every gate as passed. Its package is now
// built with npm, which rejects it.
func TestCanCompletePhase_JavaScriptBesideAGoModuleIsNotPassed(t *testing.T) {
	if testing.Short() {
		t.Skip("completes BUILD through every gate")
	}
	skipWithoutNPM(t)
	_, section := changeBeside(t, map[string]string{"web/app.js": "const invalid = ;\n"})
	stamp, err := completeBuild(t, status.ProjectTypeFeature, "", newSessionDir(t, section))
	if err == nil {
		t.Fatalf("an unbuilt JavaScript change completed BUILD (verified: %s)", stamp)
	}
	wantRejection(t, err, "build failed")
}

// Gate 9 runs the toolchain the build and tests gates run: the one the
// directory's manifest names, not the most common source extension.
func TestGate9_UsesTheManifestsToolchain(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in a temporary module")
	}
	t.Setenv("GOWORK", "off")
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":       "module example.com/m\n\ngo 1.26\n",
		"m.go":         "package m\n\nfunc M() int { return 1 }\n",
		"m_test.go":    "package m\n\nimport \"testing\"\n\nfunc TestM(t *testing.T) {\n\tif M() != 1 {\n\t\tt.Fatal(M())\n\t}\n}\n",
		"native/a.c":   "int a(void) { return 1; }\n",
		"native/b.c":   "int b(void) { return 1; }\n",
		"native/c.cpp": "int c() { return 1; }\n",
	}
	for name, content := range files {
		mustMkdir(t, filepath.Dir(filepath.Join(dir, name)))
		mustWrite(t, filepath.Join(dir, name), content)
	}
	ledger := &GateLedger{}
	if err := validateCodeDeliverables(status.PhaseV2Build, dir, inDir(dir), ledger); err != nil {
		t.Fatalf("Gate 9 ran another toolchain in a Go module: %v", err)
	}
	if stamp := ledger.Stamp(); stamp != "code-verification=passed" {
		t.Errorf("stamp = %q, want a pass", stamp)
	}
}

// Gate 9 has no Java commands, so a Java project records it as skipped, not
// passed; the build and tests gates run Maven or Gradle there.
func TestGate9_SkipsWhatItHasNoCommandsFor(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "pom.xml"), "<project/>\n")
	mustWrite(t, filepath.Join(dir, "Main.java"), "class Main {}\n")
	ledger := &GateLedger{}
	if err := validateCodeDeliverables(status.PhaseV2Build, dir, inDir(dir), ledger); err != nil {
		t.Fatal(err)
	}
	if stamp := ledger.Stamp(); stamp != "none; code-verification=skipped (no Gate 9 commands for java)" {
		t.Errorf("stamp = %q, want Gate 9 recorded as skipped for java", stamp)
	}
}

func mustMkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
}

// changeInNestedModule is a Go module whose base also holds a second module
// under sub/, and whose change commits files. go build ./... and go test ./...
// stop at sub/go.mod, so the outer module's commands never read sub/.
func changeInNestedModule(t *testing.T, files map[string]string) string {
	t.Helper()
	repo := onMain(t)
	repo.commit(t, "nested module", map[string]string{
		"sub/go.mod":  "module example.com/sub\n\ngo 1.26\n",
		"sub/item.go": "package sub\n\nconst Value = 1\n",
	})
	base := repo.run(t, "rev-parse", "HEAD")
	repo.commit(t, "change", files)
	return declareRepo(repo.dir, base)
}

// go build ./... in the outer module stops at sub/go.mod, so BUILD builds the
// nested module the change touches in its own directory, and counts its files,
// a fixture under its testdata included, as built there.
func TestCodeChange_NestedGoModuleIsBuiltInItsOwnDirectory(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"a change only in the nested module": {"sub/item.go": "package sub\n\nconst Value = 2\n"},
		"its go.mod":                         {"sub/go.mod": "module example.com/sub\n\ngo 1.25\n"},
		"a fixture under its testdata":       {"sub/testdata/case.go": "package fixture\n"},
	} {
		t.Run(name, func(t *testing.T) {
			ledger := &GateLedger{}
			code, err := validateCodeChange(newSessionDir(t, changeInNestedModule(t, files)), status.PhaseV2Build, feature(), ledger)
			if err != nil {
				t.Fatalf("rejected: %v", err)
			}
			if stamp := ledger.Stamp(); strings.Contains(stamp, "not built") {
				t.Errorf("stamp = %q, want the nested module's files built", stamp)
			}
			if sub := filepath.Join(code.dir, "sub"); !slices.Contains(code.builds, sub) {
				t.Errorf("builds %v, want %s among them", code.builds, sub)
			}
		})
	}
}

// The defect as reported: only the nested module changed, to code that does
// not compile, and BUILD passed on the outer module's build and tests.
func TestCanCompletePhase_BrokenNestedModuleIsNotPassed(t *testing.T) {
	if testing.Short() {
		t.Skip("completes BUILD through every gate")
	}
	section := changeInNestedModule(t, map[string]string{"sub/item.go": "package sub\n\nconst Value =\n"})
	stamp, err := completeBuild(t, status.ProjectTypeFeature, "", newSessionDir(t, section))
	if err == nil {
		t.Fatalf("a broken nested module completed BUILD (verified: %s)", stamp)
	}
	wantRejection(t, err, "build failed")
}
