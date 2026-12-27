package git

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/history"
)

func TestGetUncommittedFilesInProjectDirIgnoresBookkeeping(t *testing.T) {
	const seed = "{\"type\":\"seed\"}\n"
	for _, tc := range []struct {
		name           string
		trackedHistory bool
		want           []string
	}{
		{"tracked history updated after a refusal", true, nil},
		{"new history and an ordinary change", false, []string{"notes.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := setupGitRepo(t)
			write := func(name, body string) {
				t.Helper()
				path := filepath.Join(repo, name)
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0644); err != nil {
					t.Fatal(err)
				}
			}
			write("README.md", "# Test\n")
			if tc.trackedHistory {
				write(history.HistoryFilename, seed)
			}
			gittest.Run(t, repo, "add", ".")
			gittest.Run(t, repo, "commit", "-m", "Initial")
			write(history.HistoryFilename, seed+"{\"type\":\"validation.failed\"}\n")
			write(".wayfinder-cache/doc-quality-scores.json", "{}")
			write(".wayfinder-cache/code-verification/bead-1.json", "{}")
			if !tc.trackedHistory {
				write("notes.txt", "user change\n")
			}
			status := gittest.Run(t, repo, "status", "--porcelain", "--untracked-files=all")
			for _, name := range []string{history.HistoryFilename, ".wayfinder-cache/doc-quality-scores.json", ".wayfinder-cache/code-verification/bead-1.json"} {
				if !strings.Contains(status, name) {
					t.Fatalf("expected dirty fixture %s, got git status %q", name, status)
				}
			}
			got, err := New(repo).GetUncommittedFilesInProjectDir()
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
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
