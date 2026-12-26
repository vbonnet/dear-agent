//go:build darwin || linux

package validator

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}

// TestPythonSourcesWalksBelowTheRoot pins which modules the Python build check
// compiles: nested project modules are included, and code the project does not
// own is not.
func TestPythonSourcesWalksBelowTheRoot(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"pyproject.toml":                     "",
		"src/pkg/__init__.py":                "",
		"src/pkg/mod.py":                     "x = 1\n",
		"tests/test_mod.py":                  "",
		".venv/lib/site.py":                  "",
		"env/pyvenv.cfg":                     "",
		"env/lib/vendored.py":                "",
		"src/pkg/__pycache__/mod.cpython.py": "",
		"node_modules/tool/x.py":             "",
	})

	got, err := pythonSources(root)
	if err != nil {
		t.Fatalf("pythonSources: %v", err)
	}
	slices.Sort(got)
	want := []string{
		filepath.Join("src", "pkg", "__init__.py"),
		filepath.Join("src", "pkg", "mod.py"),
		filepath.Join("tests", "test_mod.py"),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("pythonSources() = %v, want %v", got, want)
	}
}

// TestRunBuildCompilesPythonBelowTheRoot is the regression test for a src/
// layout with no top-level modules: BUILD used to report success without
// running py_compile at all, so a syntax error in a module the tests never
// import passed the gate. A stand-in `python` records what it was asked to
// compile and fails on the broken module, as py_compile would.
func TestRunBuildCompilesPythonBelowTheRoot(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"pyproject.toml":    "",
		"src/pkg/ok.py":     "x = 1\n",
		"src/pkg/broken.py": "def broken(:\n",
	})

	bin := t.TempDir()
	argsFile := filepath.Join(t.TempDir(), "args")
	fake := "#!/bin/sh\necho \"$@\" > " + argsFile + "\ncase \"$*\" in *broken.py*) echo 'SyntaxError: broken.py' >&2; exit 1;; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "python"), []byte(fake), 0o755); err != nil {
		t.Fatalf("write fake python: %v", err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	res := runBuild(root, "python")
	if res.Success {
		t.Fatal("BUILD passed without compiling the modules under src/")
	}
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("python was never invoked: %v", err)
	}
	if args := string(raw); !strings.HasPrefix(args, "-m py_compile") || !strings.Contains(args, filepath.Join("src", "pkg", "ok.py")) {
		t.Fatalf("python invoked with %q, want py_compile over the nested modules", args)
	}
	if !strings.Contains(res.Output, "SyntaxError") {
		t.Fatalf("the compiler diagnostic did not reach the operator: %q", res.Output)
	}
}

// TestRunBuildPassesOptionLikeModuleNamesAsFiles: a module named like an option,
// such as -worker.py, must reach py_compile as a filename. Passed bare, it is
// parsed as an option and BUILD rejects a valid project for its filename.
func TestRunBuildPassesOptionLikeModuleNamesAsFiles(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"pyproject.toml": "",
		"-worker.py":     "x = 1\n",
	})

	bin := t.TempDir()
	// The stand-in fails, as py_compile's parser would, on any argument after
	// "-m py_compile" that starts with a dash.
	fake := "#!/bin/sh\nshift 2\nfor a in \"$@\"; do case \"$a\" in -*) echo \"unrecognized arguments: $a\" >&2; exit 2;; esac; done\n"
	if err := os.WriteFile(filepath.Join(bin, "python"), []byte(fake), 0o755); err != nil {
		t.Fatalf("write fake python: %v", err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	if res := runBuild(root, "python"); !res.Success {
		t.Fatalf("BUILD rejected a valid project for a module named -worker.py: %q", res.Output)
	}
}

// TestPythonSourcesResolvesASymlinkedRoot covers an explicitly configured
// project directory that is itself a symlink: WalkDir does not traverse a
// symlinked root, so without resolving it nothing would be compiled and BUILD
// would pass. Symlinks below the root are still not followed.
func TestPythonSourcesResolvesASymlinkedRoot(t *testing.T) {
	target := t.TempDir()
	writeTree(t, target, map[string]string{"src/pkg/mod.py": "x = 1\n"})
	outside := t.TempDir()
	writeTree(t, outside, map[string]string{"elsewhere.py": ""})
	if err := os.Symlink(outside, filepath.Join(target, "linked")); err != nil {
		t.Fatalf("symlink below root: %v", err)
	}
	link := filepath.Join(t.TempDir(), "project")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink root: %v", err)
	}

	got, err := pythonSources(link)
	if err != nil {
		t.Fatalf("pythonSources: %v", err)
	}
	want := []string{filepath.Join("src", "pkg", "mod.py")}
	if !slices.Equal(got, want) {
		t.Fatalf("pythonSources() = %v, want %v", got, want)
	}
}
