package harnessexec

import (
	"fmt"
	"os"

	"github.com/vbonnet/dear-agent/agm/internal/permissionparity/agygate"
)

// init points every test in this package at a throwaway AGY gate root and
// hooks file before any test runs, so preparing an AGY launch in a test can
// never edit the developer's real ~/.gemini hooks or ~/.agm/agy policies.
func init() {
	dir, err := os.MkdirTemp("", "agm-harnessexec-agy-gate-*")
	if err != nil {
		panic(fmt.Sprintf("create temp AGY gate dir: %v", err))
	}
	if err := agygate.IsolateForTests(dir); err != nil {
		panic(err)
	}
}
