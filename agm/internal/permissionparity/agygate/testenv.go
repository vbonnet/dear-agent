package agygate

import (
	"fmt"
	"os"
	"path/filepath"
)

// IsolateForTests points the gate's policy root and AGY hooks file at dir, so
// package tests that reach an AGY launch never touch the user's real home. A
// TestMain calls it before m.Run.
func IsolateForTests(dir string) error {
	if err := os.Setenv("AGM_AGY_GATE_ROOT", filepath.Join(dir, "agy")); err != nil {
		return fmt.Errorf("isolate AGY gate root: %w", err)
	}
	if err := os.Setenv("AGM_AGY_HOOKS_FILE", filepath.Join(dir, "gemini", "config", "hooks.json")); err != nil {
		return fmt.Errorf("isolate AGY hooks file: %w", err)
	}
	return nil
}
