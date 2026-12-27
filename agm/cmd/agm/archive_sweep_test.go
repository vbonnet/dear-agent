package main

import (
	"path/filepath"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/ops"
	"github.com/vbonnet/dear-agent/internal/gittest"
)

// A session archives itself with --async --cleanup-worktrees. The flag used to
// be read only after a synchronous archive, so it did nothing there.
func TestRepositoryToSweep(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, worktree := filepath.Join(root, "project"), filepath.Join(root, "worktree")
	gittest.InitRepo(t, repo)
	if out, err := gittest.Command(t, repo, "worktree", "add", "-b", "feature", worktree).CombinedOutput(); err != nil {
		t.Fatalf("add worktree: %v\n%s", err, out)
	}
	old := cleanupWorktrees
	t.Cleanup(func() { cleanupWorktrees = old })

	session := func(workingDirectory, project string) *ops.GetSessionResult {
		return &ops.GetSessionResult{Session: ops.SessionDetail{WorkingDirectory: workingDirectory, Project: project}}
	}
	tests := []struct {
		name    string
		asked   bool
		session *ops.GetSessionResult
		want    string
	}{
		{"works in a worktree", true, session(worktree, ""), repo},
		{"its worktree is already gone", true, session(filepath.Join(root, "gone"), repo), repo},
		{"has no repository", true, session(root, ""), ""},
		{"was not asked to clean up", false, session(worktree, repo), ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cleanupWorktrees = tc.asked
			if got := repositoryToSweep(tc.session); got != tc.want {
				t.Errorf("repositoryToSweep = %q, want %q", got, tc.want)
			}
		})
	}
}
