package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/vbonnet/dear-agent/internal/deploy"
)

// .claude/hooks/pretool-bypass-guard looks for this binary at the deployed hook
// path and falls back to a far narrower text check when it is absent. A guard
// that `make build-write-guards` builds but the canonical deploy manifest does
// not list is never installed by `dear-deploy sync` nor watched for drift, so
// the narrow fallback would quietly become the enforcement.
func TestDeployManifestInstallsTheGuard(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "deploy", "manifest.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := deploy.ParseManifest(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range m.Artifacts {
		if a.Deployed != "~/.config/claude-code/hooks/pretool-force-push-guard" {
			continue
		}
		if a.Source != "bin/pretool-force-push-guard" {
			t.Errorf("source = %q, want bin/pretool-force-push-guard", a.Source)
		}
		if a.Mode != "0755" {
			t.Errorf("mode = %q, want 0755: the hook executes it directly", a.Mode)
		}
		return
	}
	t.Error("deploy/manifest.yaml has no artifact deploying ~/.config/claude-code/hooks/pretool-force-push-guard")
}
