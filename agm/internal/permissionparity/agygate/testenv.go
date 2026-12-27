package agygate

import (
	"fmt"
	"os"
	"path/filepath"
)

// RunIsolated runs a package's tests with the gate's policy root and AGY's
// hooks file in a throwaway directory, so that no test reaching an AGY launch
// touches the user's real home, and returns the exit code for os.Exit. A
// TestMain passes it m.Run.
func RunIsolated(run func() int) int {
	dir, err := os.MkdirTemp("", "agm-agy-gate-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "create temp AGY gate dir: %v\n", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	for name, path := range map[string]string{
		rootEnv:      filepath.Join(dir, "agy"),
		hooksFileEnv: filepath.Join(dir, "gemini", "config", "hooks.json"),
	} {
		if err := os.Setenv(name, path); err != nil {
			fmt.Fprintf(os.Stderr, "isolate %s: %v\n", name, err)
			return 1
		}
	}
	return run()
}
