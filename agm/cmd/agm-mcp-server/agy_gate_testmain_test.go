package main

import (
	"os"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/permissionparity/agygate"
)

// TestMain keeps every AGY launch in this package's tests away from the real
// AGY hooks file and AGM gate storage.
func TestMain(m *testing.M) {
	os.Exit(agygate.RunIsolated(m.Run))
}
