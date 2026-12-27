package validator

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A module with its own go.work never reads the one above it, so building that
// module says nothing about a change to the root's workspace.
func TestBuildRejectsWorkspaceNoModuleReads(t *testing.T) {
	base := map[string]string{
		"go.work":         "go 1.26\n\nuse ./sub\n",
		"sub/go.work":     "go 1.26\n\nuse .\n",
		"sub/go.mod":      subGoMod,
		"sub/sub.go":      subWorking,
		"sub/sub_test.go": subTest,
	}
	r := repoWithChange(t, base, map[string]string{"go.work": "go 1.26\n\nuse (\n\t./sub\n\t./missing\n)\n"})
	t.Setenv("GOWORK", "")
	cmd := exec.Command("go", "list", "./sub/...")
	cmd.Dir = r.dir
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "missing") {
		t.Fatalf("go list at the root = %v, want the missing member:\n%s", err, out)
	}
	stamp, err := buildChange(t, r, "")
	if err == nil {
		t.Fatalf("accepted a broken workspace: %s", stamp)
	}
	wantRejection(t, err, "go.work")
}

// C++ next to a Go workspace or inside a Go module's directory is still built
// by the Makefile that owns it.
func TestBuildKeepsOtherLanguagesBesideGo(t *testing.T) {
	for _, src := range []string{"native/main.cpp", "sub/native/main.cpp"} {
		t.Run(src, func(t *testing.T) {
			base := map[string]string{
				"Makefile":        "build:\n\tc++ -fsyntax-only " + src + "\ntest:\n\tc++ -fsyntax-only -Wall " + src + "\n",
				"sub/go.mod":      subGoMod,
				"sub/sub.go":      subWorking,
				"sub/sub_test.go": subTest,
			}
			if filepath.Dir(src) == "native" {
				base["go.work"] = "go 1.26\n\nuse ./sub\n"
			}
			r := repoWithChange(t, base, map[string]string{src: "int main(){return 0;}\n"})
			stamp, err := buildChange(t, r, "")
			if err != nil || !strings.Contains(stamp, "code-verification=passed") {
				t.Fatalf("valid C++ project: %v, %s", err, stamp)
			}
		})
	}
}
