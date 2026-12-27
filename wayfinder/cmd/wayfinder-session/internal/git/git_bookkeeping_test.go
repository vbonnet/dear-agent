package git

import (
	"fmt"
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

// TestGetUncommittedFilesInProjectDirNearMisses puts every bookkeeping path
// beside names that only resemble one, in a project below the repository root.
// Only Wayfinder's own files may drop out of the answer.
func TestGetUncommittedFilesInProjectDirNearMisses(t *testing.T) {
	bookkeeping := []string{
		".wayfinder/archive.json",
		".wayfinder-cache/doc-quality-scores.json",
		".wayfinder-cache/code-verification/bead-1.json",
		history.HistoryFilename,
	}
	userChanges := []string{
		"WAYFINDER-STATUS.md",
		history.LegacyHistoryFilename,
		"CHARTER-charter.md",
		"notes.txt",
		"my-" + history.HistoryFilename,
		history.HistoryFilename + ".bak",
		".wayfinder-cache-notes.md",
		// The same names below the root belong to a nested project or the user.
		"tracked/.wayfinder/archive.json",
		"tracked/.wayfinder-cache/scores.json",
		"tracked/" + history.HistoryFilename,
	}
	for _, staged := range []bool{false, true} {
		t.Run(fmt.Sprintf("staged=%v", staged), func(t *testing.T) {
			repo := setupGitRepo(t)
			for _, dir := range []string{"", ".wayfinder/", ".wayfinder-cache/", "tracked/", "tracked/.wayfinder/", "tracked/.wayfinder-cache/"} {
				writeRepoFile(t, repo, "projects/p/"+dir+"seed.txt", "tracked\n")
			}
			gittest.Run(t, repo, "add", ".")
			gittest.Run(t, repo, "commit", "-m", "Initial")
			want := make([]string, 0, len(userChanges))
			for _, name := range userChanges {
				want = append(want, "projects/p/"+name)
			}
			slices.Sort(want)
			for _, name := range slices.Concat(bookkeeping, userChanges) {
				writeRepoFile(t, repo, "projects/p/"+name, "changed\n")
			}
			if staged {
				gittest.Run(t, repo, "add", ".")
			}

			got, err := New(filepath.Join(repo, "projects", "p")).GetUncommittedFilesInProjectDir()
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("got %q\nwant %q", got, want)
			}
		})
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
			name:    "staged rename of tracked history onto a user file",
			project: spaced,
			change: func(t *testing.T, repo string) {
				source := spaced + "/" + history.HistoryFilename
				writeRepoFile(t, repo, source, "{}\n")
				gittest.Run(t, repo, "add", source)
				gittest.Run(t, repo, "commit", "-m", "Track history")
				gittest.Run(t, repo, "mv", source, spaced+"/draft.txt")
			},
			want: []string{spaced + "/draft.txt"},
		},
		{
			name:    "unstaged modification beside project history",
			project: spaced,
			change: func(t *testing.T, repo string) {
				writeRepoFile(t, repo, spaced+"/"+history.HistoryFilename, "{}\n")
				writeRepoFile(t, repo, spaced+"/notes.txt", "editing\n")
			},
			want: []string{spaced + "/notes.txt"},
		},
		{
			name:    "unstaged deletion beside project history",
			project: spaced,
			change: func(t *testing.T, repo string) {
				writeRepoFile(t, repo, spaced+"/"+history.HistoryFilename, "{}\n")
				if err := os.Remove(filepath.Join(repo, spaced, "notes.txt")); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{spaced + "/notes.txt"},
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
		{
			name:    "new subproject that holds only bookkeeping",
			project: "projects/New Project",
			change: func(t *testing.T, repo string) {
				writeRepoFile(t, repo, "projects/New Project/"+history.HistoryFilename, "{}\n")
				writeRepoFile(t, repo, "projects/New Project/.wayfinder-cache/doc-quality-scores.json", "{}")
			},
			want: nil,
		},
		{
			name:    "new subproject with a user file beside the bookkeeping",
			project: "projects/New Project",
			change: func(t *testing.T, repo string) {
				writeRepoFile(t, repo, "projects/New Project/"+history.HistoryFilename, "{}\n")
				writeRepoFile(t, repo, "projects/New Project/notes.txt", "user change\n")
			},
			want: []string{"projects/New Project/"},
		},
		{
			name:    "untracked files hidden by the user's Git settings",
			project: "projects/Plain",
			change: func(t *testing.T, repo string) {
				gittest.Run(t, repo, "config", "status.showUntrackedFiles", "no")
				writeRepoFile(t, repo, "projects/Plain/"+history.HistoryFilename, "{}\n")
				writeRepoFile(t, repo, "projects/Plain/todo.txt", "user change\n")
			},
			want: []string{"projects/Plain/todo.txt"},
		},
		{
			name:    "user directory with the history log's name",
			project: "projects/Plain",
			change: func(t *testing.T, repo string) {
				writeRepoFile(t, repo, "projects/Plain/"+history.HistoryFilename+"/todo.txt", "user change\n")
			},
			want: []string{"projects/Plain/" + history.HistoryFilename + "/"},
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
			if strings.TrimSpace(gittest.Run(t, repo, "status", "--porcelain", "--untracked-files=all")) == "" {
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
