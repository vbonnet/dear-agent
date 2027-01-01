package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

// Only the executable is shared. Every invocation still gets its own process
// and each fixture owns its input files.
var buildCLI func() (string, error)

func TestMain(m *testing.M) {
	var dir string
	buildCLI = sync.OnceValues(func() (string, error) {
		var err error
		dir, err = os.MkdirTemp("", "engram-cli-*")
		if err != nil {
			return "", err
		}
		bin := filepath.Join(dir, "engram")
		if out, err := exec.Command("go", "build", "-o", bin, "../../../cmd/engram").CombinedOutput(); err != nil {
			return "", fmt.Errorf("build engram: %w\n%s", err, out)
		}
		return bin, nil
	})
	m.Run()
	if dir != "" {
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}

func testCLI(t *testing.T) string {
	t.Helper()
	bin, err := buildCLI()
	if err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestCLISharedAcrossFixtures(t *testing.T) {
	tokens := setupTokensTest(t)
	if setupValidateTest(t).bin != tokens.bin {
		t.Fatal("validation and token tests built separate copies of the same CLI")
	}
}
