package agent

import (
	"flag"
	"fmt"
	"os"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/permissionparity/agygate"
)

func TestMain(m *testing.M) {
	flag.Parse()
	if testing.Short() {
		fmt.Println("Skipping: requires infrastructure not available in CI")
		os.Exit(0)
	}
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
