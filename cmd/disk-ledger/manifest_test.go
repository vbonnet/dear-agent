package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/vbonnet/dear-agent/internal/deploy"
)

// deploy/manifest.yaml is the source of truth for what dear-deploy installs
// and audits. A launch agent that exists only behind a Make target is never
// staged by `dear-deploy sync` and never reported by `dear-deploy status`, so
// the schedule this command depends on could be absent with nothing noticing.
// Both the plist and the binary it executes have to be registered.
func TestDiskLedgerIsRegisteredInDeployManifest(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "deploy", "manifest.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := deploy.ParseManifest(data)
	if err != nil {
		t.Fatalf("parse manifest: %v", err)
	}

	var plist, binary bool
	for _, a := range m.Artifacts {
		switch {
		case a.Source == "deploy/launchd/com.dear-agent.disk-ledger.plist":
			plist = a.Deployed == "~/Library/LaunchAgents/com.dear-agent.disk-ledger.plist"
		case a.Kind == deploy.KindBinary && a.Source == "cmd/disk-ledger":
			// The plist's ProgramArguments runs __HOME__/go/bin/disk-ledger.
			binary = a.Deployed == "~/go/bin/disk-ledger"
		}
	}
	if !plist {
		t.Error("deploy/manifest.yaml does not register the disk-ledger launch agent at ~/Library/LaunchAgents")
	}
	if !binary {
		t.Error("deploy/manifest.yaml does not register the disk-ledger binary the launch agent executes")
	}
}
