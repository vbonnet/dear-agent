//go:build integration

package dolt_test

import (
	"os"
	"os/exec"
	"testing"
)

func TestLiveDoltWorkerResultStore(t *testing.T) {
	if os.Getenv(liveDoltGate) != "1" {
		t.Skip("set DOLT_TEST_INTEGRATION=1 to run the worker result contract on an owned live Dolt")
	}
	doltPath, err := exec.LookPath("dolt")
	if err != nil {
		t.Fatalf("resolve opted-in Dolt executable: %v", err)
	}
	root, workspace := newOwnedDoltRoot(t), newOwnedWorkspace(t)
	t.Setenv("ENGRAM_TEST_MODE", "1")
	t.Setenv("ENGRAM_TEST_WORKSPACE", workspace)
	dataDir, childEnv := initializeOwnedDolt(t, doltPath, root, workspace)
	_, config := startOwnedDolt(t, doltPath, root, dataDir, childEnv, workspace)
	adapter := openOwnedAdapter(t, &config)
	t.Cleanup(func() { _ = adapter.Close() })
	checkWorkerResultStore(t, adapter)
}
