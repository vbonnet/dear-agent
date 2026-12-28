package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/vbonnet/dear-agent/pkg/llm/quota"
)

// Launch tests must not depend on what this machine's own plans have left. A
// test of the quota check clears this and brings its own reading.
func TestMain(m *testing.M) {
	if err := os.Setenv(quota.SpawnGateOverrideEnvVar, "off"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func TestMainSmoke_Build(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping smoke test in short mode")
	}
	binPath := filepath.Join(t.TempDir(), "agm")
	cmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}
}

func TestMainSmoke_Help(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping smoke test in short mode")
	}
	binPath := filepath.Join(t.TempDir(), "agm")
	build := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}

	helpCmd := exec.Command(binPath, "--help")
	out, err := helpCmd.CombinedOutput()
	if err != nil {
		// Cobra returns exit 0 on --help, but just in case check output
		if len(out) == 0 {
			t.Fatalf("--help produced no output: %v", err)
		}
	}
	if len(out) == 0 {
		t.Fatal("--help produced no output")
	}
}
