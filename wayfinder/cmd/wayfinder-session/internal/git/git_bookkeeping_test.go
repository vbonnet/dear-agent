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
		// Paths are relative to the project root.
		{".wayfinder/archive.json", true},
		{".wayfinder-cache/", true},
		{".wayfinder-cache/doc-quality-scores.json", true},
		{".wayfinder-cache/code-verification/bead-1.json", true},
		{history.HistoryFilename, true},
		// Everything else is a user change and must keep blocking start-phase,
		// including the same names below the root, such as a nested project's.
		{"projects/p/.wayfinder/archive.json", false},
		{"projects/p/.wayfinder-cache/code-verification/bead-1.json", false},
		{"projects/p/" + history.HistoryFilename, false},
		{"docs/" + history.HistoryFilename + ".bak", false},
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

// TestGetUncommittedFilesInProjectDirPerRecord builds repositories in which
// the Wayfinder project is a subdirectory, as in a monorepo, and checks that
// bookkeeping is classified per status record and relative to the project
// root: a quoted path must not defeat the check, a staged rename must not
// hide the removal of a user file, and a bookkeeping name anywhere other than
// this project's root is still a user change.
func TestGetUncommittedFilesInProjectDirPerRecord(t *testing.T) {
	const spaced = "projects/My Project"
	for _, tc := range []struct {
		name    string
		project string
		change  func(t *testing.T, repo string)
		want    []string
	}{
		{
			name:    "history written in a project whose name needs quoting",
			project: spaced,
			change: func(t *testing.T, repo string) {
				writeRepoFile(t, repo, spaced+"/"+history.HistoryFilename, "{\"type\":\"validation.failed\"}\n")
				writeRepoFile(t, repo, spaced+"/.wayfinder-cache/doc-quality-scores.json", "{}")
			},
			want: nil,
		},
		{
			name:    "user file with a space next to the history",
			project: spaced,
			change: func(t *testing.T, repo string) {
				writeRepoFile(t, repo, spaced+"/"+history.HistoryFilename, "{}\n")
				writeRepoFile(t, repo, spaced+"/My Notes.txt", "user change\n")
			},
			want: []string{spaced + "/My Notes.txt"},
		},
		{
			name:    "staged rename of a user file onto the history name",
			project: "projects/Plain",
			change: func(t *testing.T, repo string) {
				gittest.Run(t, repo, "mv", "projects/Plain/notes.txt", "projects/Plain/"+history.HistoryFilename)
			},
			want: []string{"projects/Plain/notes.txt"},
		},
		{
			name:    "staged rename in a project whose name needs quoting",
			project: spaced,
			change: func(t *testing.T, repo string) {
				gittest.Run(t, repo, "mv", spaced+"/notes.txt", spaced+"/"+history.HistoryFilename)
			},
			want: []string{spaced + "/notes.txt"},
		},
		{
			name:    "another project's bookkeeping inside this project",
			project: "projects",
			change: func(t *testing.T, repo string) {
				writeRepoFile(t, repo, "projects/Plain/"+history.HistoryFilename, "{}\n")
				writeRepoFile(t, repo, "projects/Plain/.wayfinder-cache/doc-quality-scores.json", "{}")
			},
			want: []string{"projects/Plain/.wayfinder-cache/", "projects/Plain/" + history.HistoryFilename},
		},
		{
			name:    "user file that only resembles the history",
			project: spaced,
			change: func(t *testing.T, repo string) {
				writeRepoFile(t, repo, spaced+"/docs/"+history.HistoryFilename+".bak", "{}\n")
			},
			want: []string{spaced + "/docs/"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := setupGitRepo(t)
			writeRepoFile(t, repo, "README.md", "# Test\n")
			writeRepoFile(t, repo, spaced+"/notes.txt", "tracked\n")
			writeRepoFile(t, repo, "projects/Plain/notes.txt", "tracked\n")
			gittest.Run(t, repo, "add", ".")
			gittest.Run(t, repo, "commit", "-m", "Initial")
			tc.change(t, repo)
			if strings.TrimSpace(gittest.Run(t, repo, "status", "--porcelain")) == "" {
				t.Fatal("fixture left the work tree clean")
			}
			got, err := New(filepath.Join(repo, filepath.FromSlash(tc.project))).GetUncommittedFilesInProjectDir()
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func writeRepoFile(t *testing.T, repo, name, body string) {
	t.Helper()
	path := filepath.Join(repo, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}
