package main

import (
	"fmt"
	"os"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/permissionparity/agygate"
)

// TestMain keeps every AGY launch in this package's tests away from the real
// AGY hooks file and AGM gate storage.
func TestMain(m *testing.M) {
	gateDir, err := os.MkdirTemp("", "agm-agy-gate-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "create temp AGY gate dir: %v\n", err)
		os.Exit(1)
	}
	if err := agygate.IsolateForTests(gateDir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(gateDir)
	os.Exit(code)
}
