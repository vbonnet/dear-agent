package fsguard

import (
	"os"
	"path/filepath"
	"strings"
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
		ok, msg := g.ClassifyResolved(p)
		if ok {
			t.Errorf("path should remain blocked: %s", p)
		} else if !strings.Contains(msg, "chezmoi") {
			t.Errorf("blocked %s without chezmoi guidance: %q", p, msg)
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
		projects + "/slug/memory/../notes.md",
		projects + "/slug/memory/../../../settings.json",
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

	for _, slug := range []string{"", ".", ".."} {
		if ok, _ := g.ClassifyResolved(projects + "/" + slug + "/memory/x"); ok {
			t.Errorf("invalid project slug %q must not be exempt", slug)
		}
	}
}

func TestClaudeMemoryClassifiesResolvedDestination(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	policy := DefaultPolicy(home)
	policy.Writable = nil // The test home itself lives under the temporary directory.
	g := NewWithPolicy(policy)
	project := filepath.Join(home, ".claude", "projects", "example")
	memory := filepath.Join(project, "memory")
	if err := os.MkdirAll(memory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, ".claude"), filepath.Join(memory, "config")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(memory, filepath.Join(project, "notes")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path    string
		allowed bool
	}{
		{"memory/MEMORY.md", true},
		{"notes/MEMORY.md", true},
		{"memory/../notes.md", false},
		{"memory/config/settings.json", false},
	} {
		if got, msg := g.Classify(tc.path, project); got != tc.allowed {
			t.Errorf("Classify(%q) = %t (%s), want %t", tc.path, got, msg, tc.allowed)
		} else if !got && !strings.Contains(msg, "chezmoi") {
			t.Errorf("blocked %s without chezmoi guidance: %q", tc.path, msg)
		}
	}
}
