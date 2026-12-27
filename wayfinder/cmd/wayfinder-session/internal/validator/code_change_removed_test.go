package validator

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests cover three edges of the owning-project rule: a testdata
// fixture inside a directory the go command ignores, vendor/modules.txt as a
// Go build input, and a deleted file, which is judged by the project that
// held it on the base side.

// changeRemoving is changeIn whose change also removes the base files remove.
func changeRemoving(t *testing.T, base, change map[string]string, remove ...string) (fixRepo, string) {
	t.Helper()
	repo := onMain(t)
	repo.commit(t, "base", base)
	commit := repo.run(t, "rev-parse", "HEAD")
	repo.write(t, change)
	repo.run(t, append([]string{"rm", "--quiet", "-r"}, remove...)...)
	repo.run(t, "add", "--all")
	repo.run(t, "commit", "--quiet", "-m", "change")
	return repo, commit
}

// wantBuilt fails unless the code-change check accepted the change with every
// changed file built.
func wantBuilt(t *testing.T, repo fixRepo, commit string) {
	t.Helper()
	if _, stamp, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, commit)), feature()); err != nil || strings.Contains(stamp, "not built") {
		t.Errorf("got %q, %v; want every changed file counted as built", stamp, err)
	}
}

// The go command skips a directory whose name begins with a dot or an
// underscore before it reaches any testdata directory inside, so a fixture
// there is read by no test. One under an ordinary testdata directory is.
func TestCodeChange_FixtureUnderAGoIgnoredDirectory(t *testing.T) {
	for _, dir := range []string{"_tools/testdata", ".tools/testdata", "greet/_old/testdata"} {
		t.Run(dir, func(t *testing.T) {
			repo, commit := changeIn(t, nil, map[string]string{dir + "/broken.go": "package broken\n\nconst Broken =\n"})
			_, _, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, commit)), feature())
			wantRejection(t, err, dir+"/broken.go (go)")
		})
	}
	t.Run("an ordinary testdata fixture", func(t *testing.T) {
		repo, commit := changeIn(t, nil, map[string]string{"greet/testdata/broken.go": "package broken\n\nconst Broken =\n", "greet/testdata/_input.go": "package input\n"})
		wantBuilt(t, repo, commit)
	})
}

// vendor/modules.txt is what the go command checks the vendor tree against,
// so it is a Go build input like go.mod and go.sum.
func TestCodeChange_VendorManifestIsABuildInput(t *testing.T) {
	listing := "# example.com/dep v1.0.0\n## explicit\nexample.com/dep\n"
	base := map[string]string{"vendor/modules.txt": listing, "vendor/example.com/dep/dep.go": "package dep\n"}
	t.Run("a change to it alone is a built code change", func(t *testing.T) {
		repo, commit := changeIn(t, base, map[string]string{"vendor/modules.txt": listing + "# example.com/other v1.0.0\n"})
		wantBuilt(t, repo, commit)
	})
	t.Run("an uncommitted change to it holds BUILD up", func(t *testing.T) {
		repo, commit := changeIn(t, base, map[string]string{"greet/greet.go": greetAfter})
		repo.write(t, map[string]string{"vendor/modules.txt": ""})
		_, _, err := checkCodeChange(t, newSessionDir(t, declareRepo(repo.dir, commit)), feature())
		wantRejection(t, err, "has uncommitted changes: vendor/modules.txt")
	})
}

// A deleted file counts as built when the project that held it on the base
// side is built, since that build shows the rest works without it.
func TestCodeChange_DeletedFilesBelongToTheirBaseProject(t *testing.T) {
	t.Run("a cgo package beside a root Makefile", func(t *testing.T) {
		repo, commit := changeRemoving(t, map[string]string{
			"Makefile":      "test:\n\tgo test ./...\n",
			"pkg/native.c":  "int native(void) { return 1; }\n",
			"pkg/native.h":  "int native(void);\n",
			"pkg/native.go": "package pkg\n\n// #include \"native.h\"\nimport \"C\"\n\nfunc Native() int { return int(C.native()) }\n",
			"pkg/doc_go.go": "package pkg\n",
		}, map[string]string{"greet/greet.go": greetAfter}, "pkg")
		wantBuilt(t, repo, commit)
	})
	t.Run("a vendored package no longer imported", func(t *testing.T) {
		listed := "# example.com/dep v1.0.0\n## explicit\nexample.com/dep\nexample.com/dep/spare\n"
		repo, commit := changeRemoving(t, map[string]string{
			"vendor/modules.txt":                    listed,
			"vendor/example.com/dep/dep.go":         "package dep\n",
			"vendor/example.com/dep/spare/spare.go": "package spare\n",
		}, map[string]string{"vendor/modules.txt": "# example.com/dep v1.0.0\n## explicit\nexample.com/dep\n"}, "vendor/example.com/dep/spare")
		wantBuilt(t, repo, commit)
	})
	// BUILD selects a nested module below Repo as a build directory of its
	// own, so the deleted file's base project is built.
	t.Run("a deleted file in a nested module below Repo", func(t *testing.T) {
		repo, commit := changeRemoving(t, map[string]string{
			"client/package.json":   webPackage,
			"client/app.js":         webApp,
			"client/tools/go.mod":   "module example.com/tools\n\ngo 1.26\n",
			"client/tools/tool.go":  "package tools\n\nconst Tool = 1\n",
			"client/tools/extra.go": "package tools\n\nconst Extra = 1\n",
		}, nil, "client/tools/extra.go")
		section := declareRepo(filepath.Join(repo.dir, "client"), commit)
		if _, stamp, err := checkCodeChange(t, newSessionDir(t, section), feature()); err != nil || strings.Contains(stamp, "not built") {
			t.Errorf("got %q, %v; want the deleted file counted as built by client/tools", stamp, err)
		}
	})
}

// A cached Gate 9 pass stands for the vendor tree too: emptying
// vendor/modules.txt in the checkout makes the next run verify again, and
// that run fails as go test does.
func TestGate9_VendorManifestIsPartOfTheCheckout(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go mod vendor, go build and go test in a temporary module")
	}
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOPROXY", "off")
	dep := canonicalTempDir(t)
	mustWrite(t, filepath.Join(dep, "go.mod"), "module example.com/api\n\ngo 1.26\n")
	mustWrite(t, filepath.Join(dep, "api.go"), "package api\n\nfunc Value() int { return 1 }\n")
	repo := newFixtureRepo(t, map[string]string{"a": "hello"})
	repo.write(t, map[string]string{
		"go.mod":   "module example.com/greet\n\ngo 1.26\n\nrequire example.com/api v0.0.0\n\nreplace example.com/api => " + dep + "\n",
		"a/use.go": "package greet\n\nimport \"example.com/api\"\n\nfunc Use() int { return api.Value() }\n",
	})
	vendor := exec.Command("go", "mod", "vendor")
	vendor.Dir = repo.dir
	if output, err := vendor.CombinedOutput(); err != nil {
		t.Fatalf("go mod vendor: %v\n%s", err, output)
	}
	repo.run(t, "add", "--all")
	repo.run(t, "commit", "--quiet", "-m", "vendor")
	session := newSessionDir(t, "")
	for _, want := range []string{"code-verification=passed", "code-verification=passed (cached)"} {
		if stamp, err := gate9Stamp(t, session, repo.dir); err != nil || stamp != want {
			t.Fatalf("got %q, %v; want %q", stamp, err, want)
		}
	}
	manifest := filepath.Join(repo.dir, "vendor", "modules.txt")
	before, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, manifest, "")
	if stamp, err := gate9Stamp(t, session, repo.dir); err == nil {
		t.Errorf("got %q with an emptied vendor/modules.txt; want the run verified again and failed", stamp)
	}
	t.Run("the input hash covers it", func(t *testing.T) {
		emptied, err := currentInputHash(repo.dir)
		if err != nil {
			t.Fatal(err)
		}
		mustWrite(t, manifest, string(before))
		listed, err := currentInputHash(repo.dir)
		if err != nil {
			t.Fatal(err)
		}
		if emptied == listed {
			t.Error("the Gate 9 input hash is the same with and without vendor/modules.txt's contents")
		}
	})
}
