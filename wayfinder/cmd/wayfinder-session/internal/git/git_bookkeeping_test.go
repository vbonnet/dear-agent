package git

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/history"
)

// commitReadme commits a README so the repo has a clean base to dirty.
func commitReadme(t *testing.T, repoDir string) {
	t.Helper()
	os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("# Test\n"), 0644)
	gittest.Command(t, repoDir, "add", ".").Run()
	gittest.Command(t, repoDir, "commit", "-m", "Initial").Run()
}

// writeGateCache writes files the way the doc-quality and code-verification
// gates do under .wayfinder-cache/.
func writeGateCache(t *testing.T, repoDir string) {
	t.Helper()
	cacheDir := filepath.Join(repoDir, ".wayfinder-cache", "code-verification")
	os.MkdirAll(cacheDir, 0755)
	os.WriteFile(filepath.Join(repoDir, ".wayfinder-cache", "doc-quality-scores.json"), []byte("{}"), 0644)
	os.WriteFile(filepath.Join(cacheDir, "bead-1.json"), []byte("{}"), 0644)
}

func TestGetUncommittedFilesInProjectDirIgnoresBookkeeping(t *testing.T) {
	tests := []struct {
		name      string
		setup     func(t *testing.T) string
		wantFiles []string
	}{
		{
			name: "history log appended after commit and gate cache are ignored",
			setup: func(t *testing.T) string {
				repoDir := setupGitRepo(t)
				os.WriteFile(filepath.Join(repoDir, history.HistoryFilename), []byte("{\"type\":\"seed\"}\n"), 0644)
				commitReadme(t, repoDir)

				// A refused start-phase appends a validation.failed event.
				f, _ := os.OpenFile(filepath.Join(repoDir, history.HistoryFilename), os.O_APPEND|os.O_WRONLY, 0644)
				f.WriteString("{\"type\":\"validation.failed\"}\n")
				f.Close()
				writeGateCache(t, repoDir)
				return repoDir
			},
			wantFiles: nil,
		},
		{
			name: "ordinary uncommitted file still reported beside bookkeeping",
			setup: func(t *testing.T) string {
				repoDir := setupGitRepo(t)
				commitReadme(t, repoDir)
				os.WriteFile(filepath.Join(repoDir, history.HistoryFilename), []byte("{}\n"), 0644)
				writeGateCache(t, repoDir)
				os.WriteFile(filepath.Join(repoDir, "notes.txt"), []byte("user change\n"), 0644)
				return repoDir
			},
			wantFiles: []string{"notes.txt"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := New(tt.setup(t)).GetUncommittedFilesInProjectDir()
			if err != nil {
				t.Fatalf("GetUncommittedFilesInProjectDir() error = %v", err)
			}
			if len(got) != len(tt.wantFiles) {
				t.Fatalf("got %v, want %v", got, tt.wantFiles)
			}
			for _, want := range tt.wantFiles {
				if !slices.Contains(got, want) {
					t.Errorf("got %v, missing %q", got, want)
				}
			}
		})
	}
}

func TestIsWayfinderBookkeeping(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{".wayfinder/archive.json", true},
		{"projects/p/.wayfinder/archive.json", true},
		{".wayfinder-cache/", true},
		{".wayfinder-cache/doc-quality-scores.json", true},
		{"projects/p/.wayfinder-cache/code-verification/bead-1.json", true},
		{history.HistoryFilename, true},
		{"projects/p/" + history.HistoryFilename, true},
		// Everything else is a user change and must keep blocking start-phase.
		{"WAYFINDER-STATUS.md", false},
		{history.LegacyHistoryFilename, false},
		{"CHARTER-charter.md", false},
		{"notes.txt", false},
		{"my-" + history.HistoryFilename, false},
		{history.HistoryFilename + ".bak", false},
		{".wayfinder-cache-notes.md", false},
		{"src/wayfinder-cache/x.go", false},
	}
	for _, tt := range tests {
		if got := isWayfinderBookkeeping(tt.path); got != tt.want {
			t.Errorf("isWayfinderBookkeeping(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
}
