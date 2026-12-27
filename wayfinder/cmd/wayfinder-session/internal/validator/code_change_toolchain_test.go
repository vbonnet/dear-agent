package validator

import (
	"os"
	"path/filepath"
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
		{name: "javascript beside a Go module", files: map[string]string{"web/app.js": "const invalid = ;\n"}, language: "javascript"},
		{name: "C outside any Go package", files: map[string]string{"native/lib.c": "int lib(void) { return 1; }\n"}, language: "c++"},
		{name: "a pyproject Python tool", files: map[string]string{"tools/pyproject.toml": "[project]\nname = \"gen\"\n", "tools/gen.py": "print('gen')\n"}, language: "python"},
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
		_, section := changeBeside(t, map[string]string{"web/app.js": "const invalid = ;\n"})
		infrastructure := &status.StatusV2{ProjectType: status.ProjectTypeInfrastructure}
		_, stamp, err := checkCodeChange(t, newSessionDir(t, section), infrastructure)
		if err != nil {
			t.Fatalf("rejected: %v", err)
		}
		if !strings.Contains(stamp, "not built or tested: web/app.js (javascript)") {
			t.Errorf("stamp = %q, want the JavaScript named as not built", stamp)
		}
	})
	t.Run("beside Go that is built, the rest is named", func(t *testing.T) {
		_, section := changeBeside(t, map[string]string{"greet/greet.go": greetAfter, "web/app.js": "const invalid = ;\n"})
		_, stamp, err := checkCodeChange(t, newSessionDir(t, section), feature())
		if err != nil {
			t.Fatalf("rejected: %v", err)
		}
		if !strings.Contains(stamp, "not built or tested: web/app.js (javascript)") {
			t.Errorf("stamp = %q, want the JavaScript named as not built", stamp)
		}
	})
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
// build and tests and recorded every gate as passed.
func TestCanCompletePhase_JavaScriptBesideAGoModuleIsNotPassed(t *testing.T) {
	if testing.Short() {
		t.Skip("completes BUILD through every gate")
	}
	_, section := changeBeside(t, map[string]string{"web/app.js": "const invalid = ;\n"})
	stamp, err := completeBuild(t, status.ProjectTypeFeature, "", newSessionDir(t, section))
	if err == nil {
		t.Fatalf("an unbuilt JavaScript change completed BUILD (verified: %s)", stamp)
	}
	wantRejection(t, err, "BUILD can't verify the javascript changes")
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
	if err := validateCodeDeliverables(status.PhaseV2Build, dir, dir, ledger); err != nil {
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
	if err := validateCodeDeliverables(status.PhaseV2Build, dir, dir, ledger); err != nil {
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

func TestCodeChange_NestedGoModuleIsNotBuiltByTheOuterOne(t *testing.T) {
	broken := map[string]string{"sub/item.go": "package sub\n\nconst Value =\n"}
	t.Run("a change only in the nested module", func(t *testing.T) {
		_, _, err := checkCodeChange(t, newSessionDir(t, changeInNestedModule(t, broken)), feature())
		wantRejection(t, err, "BUILD can't verify the go changes")
		wantRejection(t, err, "sub/item.go (go)")
		wantRejection(t, err, "stop at a nested go.mod")
	})
	t.Run("its go.mod is the nested module's too", func(t *testing.T) {
		section := changeInNestedModule(t, map[string]string{"sub/go.mod": "module example.com/sub\n\ngo 1.25\n"})
		_, _, err := checkCodeChange(t, newSessionDir(t, section), feature())
		wantRejection(t, err, "sub/go.mod (go)")
	})
	t.Run("beside a built change, it is named", func(t *testing.T) {
		section := changeInNestedModule(t, map[string]string{"greet/greet.go": greetAfter, "sub/item.go": "package sub\n\nconst Value =\n"})
		_, stamp, err := checkCodeChange(t, newSessionDir(t, section), feature())
		if err != nil {
			t.Fatalf("rejected: %v", err)
		}
		if !strings.Contains(stamp, "not built or tested: sub/item.go (go)") {
			t.Errorf("stamp = %q, want the nested module's file named as not built", stamp)
		}
	})
	t.Run("a fixture under the nested module's testdata is the nested module's", func(t *testing.T) {
		section := changeInNestedModule(t, map[string]string{"sub/testdata/case.go": "package fixture\n"})
		_, _, err := checkCodeChange(t, newSessionDir(t, section), feature())
		wantRejection(t, err, "sub/testdata/case.go (go)")
	})
	t.Run("a module under testdata is a fixture the outer tests read", func(t *testing.T) {
		repo := onMain(t)
		repo.commit(t, "fixture", map[string]string{
			"greet/testdata/mod/go.mod": "module example.com/fixture\n\ngo 1.26\n",
			"greet/testdata/mod/m.go":   "package m\n",
		})
		base := repo.run(t, "rev-parse", "HEAD")
		repo.commit(t, "change", map[string]string{"greet/testdata/mod/m.go": "package m\n\nconst M = 1\n"})
		_, stamp, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, base)), feature())
		if err != nil || strings.Contains(stamp, "not built") {
			t.Errorf("got %q, %v; want the fixture counted as built with the outer module", stamp, err)
		}
	})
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
	wantRejection(t, err, "BUILD can't verify the go changes")
}
