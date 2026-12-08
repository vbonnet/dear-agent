package deploy

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestEveryBuiltWriteGuardIsInTheManifest pins that each PreToolUse guard
// `make build-write-guards` produces is also declared in deploy/manifest.yaml.
// The post-merge rollout runs `dear-deploy sync`, which installs only manifest
// artifacts: a guard built by the Makefile but absent from the manifest is
// compiled in the deployment worktree and discarded, so a hook that
// settings.json registers would point at a binary that was never installed.
func TestEveryBuiltWriteGuardIsInTheManifest(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	makefile, err := os.ReadFile(filepath.Join(repoRoot, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	_, target, found := strings.Cut(string(makefile), "\nbuild-write-guards:\n")
	if !found {
		t.Fatal("Makefile has no build-write-guards target")
	}
	if recipe, _, ended := strings.Cut(target, "\n\n"); ended {
		target = recipe
	}
	built := regexp.MustCompile(`-o (bin/pretool-[a-z-]+) `).FindAllStringSubmatch(target, -1)
	if len(built) == 0 {
		t.Fatal("build-write-guards builds no pretool-* binaries; the target's shape changed")
	}

	data, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "manifest.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := ParseManifest(data)
	if err != nil {
		t.Fatalf("ParseManifest(deploy/manifest.yaml): %v", err)
	}
	bySource := make(map[string]Artifact, len(m.Artifacts))
	for _, a := range m.Artifacts {
		bySource[a.Source] = a
	}

	for _, match := range built {
		source := match[1]
		a, ok := bySource[source]
		if !ok {
			t.Errorf("%s is built by build-write-guards but not declared in deploy/manifest.yaml, so dear-deploy sync never installs it", source)
			continue
		}
		wantDeployed := "~/.config/claude-code/hooks/" + filepath.Base(source)
		if a.Deployed != wantDeployed {
			t.Errorf("%s deploys to %q, want %q (where settings.json references the hooks)", source, a.Deployed, wantDeployed)
		}
		if a.Mode != "0755" {
			t.Errorf("%s has mode %q, want 0755 for an executable hook", source, a.Mode)
		}
	}
}
