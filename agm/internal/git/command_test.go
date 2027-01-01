package git

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A git command that is started directly works on the repository the environment
// names. For a deletion, that is the wrong one's answer (see gitCommand).
func TestGitIsStartedInOnePlace(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	direct := regexp.MustCompile(`exec\.Command(Context)?\([^)]*"git"`)
	for _, file := range files {
		if file == "command.go" || strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if call := direct.Find(source); call != nil {
			t.Errorf("%s starts git with %s, not with gitCommand", file, call)
		}
	}
}
