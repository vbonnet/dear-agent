package agent

import (
	"path/filepath"
	"slices"
	"testing"
)

// A new harness must say where its worktrees go before it can be added,
// because nothing else would notice that they are never cleaned up.
func TestEveryHarnessDeclaresWhereItsWorktreesGo(t *testing.T) {
	for _, name := range KnownHarnesses() {
		if harnessWorktreeLocations[name] == nil {
			t.Errorf("harness %s has no entry in harnessWorktreeLocations; use noWorktrees if it makes none", name)
		}
	}
	for name := range harnessWorktreeLocations {
		if !slices.Contains(KnownHarnesses(), name) {
			t.Errorf("harnessWorktreeLocations names unknown harness %s", name)
		}
	}
}

func TestAllWorktreeLocations(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	got := AllWorktreeLocations("/home/u")
	if !slices.Contains(got.Folders, "/home/u/worktrees") {
		t.Errorf("Folders = %v", got.Folders)
	}
	if !slices.Equal(got.OwnChildren, []string{"/home/u/.codex/worktrees"}) {
		t.Errorf("OwnChildren = %v", got.OwnChildren)
	}
	if !slices.Equal(got.Repositories, []string{"/home/u/src"}) {
		t.Errorf("Repositories = %v", got.Repositories)
	}
	want := []string{filepath.Join(".claude", "worktrees"), filepath.Join(".gemini", "worktrees")}
	if !slices.Equal(got.InRepo, want) {
		t.Errorf("InRepo = %v, want %v, each once", got.InRepo, want)
	}

	t.Setenv("CODEX_HOME", "/opt/codex")
	if got := AllWorktreeLocations("/home/u").OwnChildren; !slices.Equal(got, []string{"/opt/codex/worktrees"}) {
		t.Errorf("OwnChildren with CODEX_HOME = %v", got)
	}
}
