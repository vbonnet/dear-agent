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
	// A single build output can serve multiple callers. Check each installed
	// path independently so the order of the manifest cannot hide a bad entry.
	home := t.TempDir()
	checkDestination := func(source, dest string) {
		t.Helper()
		matches := 0
		for _, a := range m.Artifacts {
			if a.DeployedPath(home) != dest {
				continue
			}
			matches++
			if a.Source != source || a.IsBinary() {
				t.Errorf("%s must install %s as a file, got source %q and kind %q", dest, source, a.Source, a.Kind)
			}
			if mode, err := a.FileMode(); err != nil || mode != 0o755 {
				t.Errorf("%s has mode %q, want 0755", dest, a.Mode)
			}
		}
		if matches != 1 {
			t.Errorf("want one manifest entry installing %s at %s, got %d", source, dest, matches)
		}
	}

	for _, match := range built {
		source := match[1]
		name := filepath.Base(source)
		checkDestination(source, filepath.Join(home, ".config", "claude-code", "hooks", name))
		if name == "pretool-supervisor-guard" {
			checkDestination(source, filepath.Join(home, "go", "bin", name))
		}
	}
}
