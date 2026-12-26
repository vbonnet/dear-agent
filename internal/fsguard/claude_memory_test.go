package fsguard

import (
	"path/filepath"
	"testing"
)

// TestClaudeMemoryCarveout pins the exemption for Claude Code's per-session
// memory store, and — more importantly — pins how narrow it is. Everything else
// under ~/.claude stays blocked.
func TestClaudeMemoryCarveout(t *testing.T) {
	home := "/Users/tester"
	g := &Guard{Home: home}
	projects := filepath.Join(home, ".claude", "projects")

	allowed := []string{
		filepath.Join(projects, "-Users-tester", "memory"),
		filepath.Join(projects, "-Users-tester", "memory", "MEMORY.md"),
		filepath.Join(projects, "-Users-tester", "memory", "project_thing.md"),
		filepath.Join(projects, "-Users-tester-src-repo", "memory", "nested", "a.md"),
	}
	for _, p := range allowed {
		ok, msg := g.ClassifyResolved(p)
		if !ok {
			t.Errorf("memory path should be writable: %s (%s)", p, msg)
		}
	}

	blocked := []string{
		// The transcripts next to the memory dir must stay protected.
		filepath.Join(projects, "-Users-tester", "sessions", "abc.jsonl"),
		filepath.Join(projects, "-Users-tester", "notes.md"),
		// The projects root itself, and the slug directory, are not exempt.
		projects,
		filepath.Join(projects, "-Users-tester"),
		// Other ~/.claude configuration remains chezmoi territory.
		filepath.Join(home, ".claude", "settings.json"),
		filepath.Join(home, ".claude", "CLAUDE.md"),
		filepath.Join(home, ".claude", "hooks", "sessionend-closeout"),
		// A "memory" directory at the wrong depth must not qualify.
		filepath.Join(home, ".claude", "memory", "x.md"),
		filepath.Join(projects, "memory"),
	}
	for _, p := range blocked {
		ok, _ := g.ClassifyResolved(p)
		if ok {
			t.Errorf("path should remain blocked: %s", p)
		}
	}
}

// TestClaudeMemoryCarveout_NoTraversal ensures the slug cannot walk upwards out
// of the projects tree to re-enter protected config.
func TestClaudeMemoryCarveout_NoTraversal(t *testing.T) {
	home := "/Users/tester"
	g := &Guard{Home: home}
	projects := filepath.Join(home, ".claude", "projects")

	for _, p := range []string{
		projects + "/..|memory",
		projects + "/../memory/settings.json",
		projects + "/x/../../memory/settings.json",
	} {
		// Classify (not ClassifyResolved) so the path goes through cleaning,
		// which is how real callers reach the guard.
		ok, _ := g.Classify(p, home)
		if ok {
			t.Errorf("traversal must not be exempt: %s", p)
		}
	}

	// A literal ".." segment handed straight to ClassifyResolved is rejected too.
	if ok, _ := g.ClassifyResolved(projects + "/slug/../../memory/x"); ok {
		t.Error("unresolved traversal must not be exempt")
	}
}
