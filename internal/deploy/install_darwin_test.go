package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

func TestAtomicInstallSignsDarwinExecutable(t *testing.T) {
	repo, _, _ := gitRepo(t)
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOOS", "darwin")
	t.Setenv("GOARCH", runtime.GOARCH)
	for name, content := range map[string]string{
		"go.mod":  "module example.com/install-test\n\ngo 1.22\n",
		"main.go": "package main\nfunc main() { println(\"installed executable\") }\n",
	} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := gittest.Output(t, repo, "add", "go.mod", "main.go"); err != nil {
		t.Fatalf("add install fixture: %v\n%s", err, out)
	}
	if out, err := gittest.Output(t, repo, "commit", "-qm", "add install fixture"); err != nil {
		t.Fatalf("commit install fixture: %v\n%s", err, out)
	}

	target := filepath.Join(t.TempDir(), "install-fixture")
	if _, err := AtomicInstall(".", target, "HEAD", Options{RepoRoot: repo}); err != nil {
		t.Fatalf("install executable: %v", err)
	}
	requirement := `=identifier "com.dear-agent.install-fixture"`
	if out, err := exec.Command("/usr/bin/codesign", "--verify", "--strict", "-R", requirement, target).CombinedOutput(); err != nil {
		t.Fatalf("installed executable failed signature verification: %v\n%s", err, out)
	}
	if out, err := exec.Command(target).CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "installed executable" {
		t.Fatalf("run installed executable: %v\n%s", err, out)
	}
}

func TestAtomicInstallPreservesPreviousExecutableOnSigningFailure(t *testing.T) {
	repo, _, head := gitRepo(t)
	origBuild := buildBinary
	buildBinary = func(_, _, outPath string) error {
		// An empty directory is a real codesign failure, even though
		// codesign is able to sign arbitrary regular files on macOS.
		if err := os.Remove(outPath); err != nil {
			return err
		}
		return os.Mkdir(outPath, 0o755)
	}
	t.Cleanup(func() { buildBinary = origBuild })
	stubVersion(t, head, false, nil)
	target := filepath.Join(t.TempDir(), "install-fixture")
	if err := os.WriteFile(target, []byte("previous executable"), 0o755); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := AtomicInstall(".", target, "HEAD", Options{RepoRoot: repo}); err == nil || !strings.Contains(err.Error(), "sign") {
		t.Fatalf("want signing failure, got %v", err)
	}
	after, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Error("signing failure replaced the previous executable")
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "previous executable" {
		t.Fatalf("previous executable = %q, %v", got, err)
	}
	assertNoTempLeftover(t, filepath.Dir(target), filepath.Base(target))
}
