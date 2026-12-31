package vcs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

func TestTrackDeleteBeforeFirstCommit(t *testing.T) {
	dir := t.TempDir()
	gittest.Run(t, dir, "init", "-b", "main")
	repo, err := ensureTestRepo(t, dir, "", "", "main")
	if err != nil {
		t.Fatal(err)
	}
	if hash, err := repo.TrackDelete("gone.ai.md", ""); err != nil || hash != "" {
		t.Fatalf("deleting an unknown memory returned %q, %v", hash, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "first.ai.md"), []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	if hash, err := repo.TrackChange("first.ai.md", ""); err != nil || hash == "" {
		t.Fatalf("first memory commit returned %q, %v", hash, err)
	}
}

func TestTrackDeleteOnlyCommitsTrackedDeletions(t *testing.T) {
	const name, companion = "note.ai.md", "note.why.md"
	for _, tc := range []struct {
		name      string
		recreated bool
	}{
		{"absent primary", false},
		{"untracked primary", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := gittest.NewRepo(t)
			repo, err := ensureTestRepo(t, dir, "", "", "main")
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, companion)
			if err := os.WriteFile(path, []byte("reason"), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := repo.TrackChange(companion, "reason"); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if tc.recreated {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("draft"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			hash, err := repo.TrackDelete(name, "")
			if err != nil || hash == "" {
				t.Fatalf("tracked companion deletion returned %q, %v", hash, err)
			}
			if got := gittest.Run(t, dir, "show", "--format=", "--name-status", hash); got != "D\t"+companion+"\n" {
				t.Fatalf("committed changes = %q", got)
			}
			if hash, err := repo.TrackDelete(name, ""); err != nil || hash != "" {
				t.Fatalf("repeated deletion returned %q, %v", hash, err)
			}
		})
	}
}

func TestTrackingRevertedMemoryPreservesStagedContent(t *testing.T) {
	const name = "note.ai.md"
	dir := gittest.NewRepo(t)
	repo, err := ensureTestRepo(t, dir, "", "", "main")
	if err != nil {
		t.Fatal(err)
	}
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, path), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(name, "original")
	initial, err := repo.TrackChange(name, "initial")
	if err != nil {
		t.Fatal(err)
	}
	write(name, "staged")
	write("other.ai.md", "private")
	if err := repo.StageFiles(name, "other.ai.md"); err != nil {
		t.Fatal(err)
	}
	write(name, "original")
	before := gittest.Run(t, dir, "write-tree")
	for _, tc := range []struct {
		op    string
		track func(string, string) (string, error)
	}{
		{"delete", repo.TrackDelete},
		{"change", repo.TrackChange},
	} {
		if hash, err := tc.track(name, ""); err != nil || hash != "" {
			t.Errorf("%s of unchanged memory returned %q, %v", tc.op, hash, err)
		}
		if got := gittest.Run(t, dir, "write-tree"); got != before {
			t.Errorf("%s changed the staged tree", tc.op)
		}
	}
	if head, err := repo.HeadHash(); err != nil || head != initial {
		t.Fatalf("HEAD = %q, %v, want %q", head, err, initial)
	}
	// Adding its companion must not consume the reverted memory's staged edit.
	write("note.why.md", "reason")
	if hash, err := repo.TrackChange("note.why.md", ""); err != nil || hash == "" {
		t.Fatalf("new companion commit returned %q, %v", hash, err)
	}
	if got := gittest.Run(t, dir, "show", ":"+name); got != "staged" {
		t.Errorf("staged memory = %q, want staged", got)
	}
}
