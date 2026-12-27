package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

// initTestRepo creates a git repo in tmpDir with an initial commit.
func initTestRepo(t *testing.T, tmpDir string) {
	t.Helper()

	gittest.InitRepo(t, tmpDir)
}

// TestListWorktrees_NoExtraWorktrees verifies that listing worktrees with only
// the main worktree returns a single entry marked as IsMain.
func TestListWorktrees_NoExtraWorktrees(t *testing.T) {
	tmpDir := t.TempDir()
	initTestRepo(t, tmpDir)

	worktrees, err := ListWorktrees(tmpDir)
	if err != nil {
		t.Fatalf("ListWorktrees failed: %v", err)
	}

	if len(worktrees) != 1 {
		t.Fatalf("Expected 1 worktree, got %d", len(worktrees))
	}

	if !worktrees[0].IsMain {
		t.Error("Expected first worktree to be main")
	}
	// git resolves symlinks (e.g. /var -> /private/var on macOS) when
	// reporting worktree paths; resolve our expectation the same way.
	expectedPath, err := filepath.EvalSymlinks(tmpDir)
	if err != nil {
		expectedPath = tmpDir
	}
	if worktrees[0].Path != expectedPath {
		t.Errorf("Expected path %q, got %q", expectedPath, worktrees[0].Path)
	}
}

// TestListWorktrees_MultipleWorktrees creates 2 additional worktrees and
// verifies all 3 (main + 2) are listed with correct branches.
func TestListWorktrees_MultipleWorktrees(t *testing.T) {
	tmpDir := t.TempDir()
	initTestRepo(t, tmpDir)

	// Create two worktrees
	wt1Path := filepath.Join(t.TempDir(), "wt1")
	wt2Path := filepath.Join(t.TempDir(), "wt2")

	if output, err := gittest.Command(t, tmpDir, "worktree", "add", wt1Path, "-b", "feature-1").CombinedOutput(); err != nil {
		t.Fatalf("Failed to add worktree 1: %v\nOutput: %s", err, output)
	}
	if output, err := gittest.Command(t, tmpDir, "worktree", "add", wt2Path, "-b", "feature-2").CombinedOutput(); err != nil {
		t.Fatalf("Failed to add worktree 2: %v\nOutput: %s", err, output)
	}

	worktrees, err := ListWorktrees(tmpDir)
	if err != nil {
		t.Fatalf("ListWorktrees failed: %v", err)
	}

	if len(worktrees) != 3 {
		t.Fatalf("Expected 3 worktrees, got %d", len(worktrees))
	}

	// Verify main worktree
	if !worktrees[0].IsMain {
		t.Error("Expected first worktree to be main")
	}

	// Collect branch names from non-main worktrees
	branches := make(map[string]bool)
	for _, wt := range worktrees {
		if !wt.IsMain {
			branches[wt.Branch] = true
		}
	}

	if !branches["feature-1"] {
		t.Error("Expected to find branch 'feature-1'")
	}
	if !branches["feature-2"] {
		t.Error("Expected to find branch 'feature-2'")
	}
}

// TestListWorktrees_DetachedHead creates a worktree in detached HEAD state
// and verifies it's listed with an empty Branch field.
func TestListWorktrees_DetachedHead(t *testing.T) {
	tmpDir := t.TempDir()
	initTestRepo(t, tmpDir)

	// Get the HEAD commit hash
	hashOut, err := gittest.Command(t, tmpDir, "rev-parse", "HEAD").CombinedOutput()
	if err != nil {
		t.Fatalf("Failed to get HEAD hash: %v", err)
	}
	commitHash := strings.TrimSpace(string(hashOut))

	// Create a worktree in detached HEAD state (checkout a commit directly)
	detachedPath := filepath.Join(t.TempDir(), "detached-wt")
	if output, err := gittest.Command(t, tmpDir, "worktree", "add", "--detach", detachedPath, commitHash).CombinedOutput(); err != nil {
		t.Fatalf("Failed to add detached worktree: %v\nOutput: %s", err, output)
	}

	worktrees, err := ListWorktrees(tmpDir)
	if err != nil {
		t.Fatalf("ListWorktrees failed: %v", err)
	}

	if len(worktrees) != 2 {
		t.Fatalf("Expected 2 worktrees, got %d", len(worktrees))
	}

	// git resolves symlinks (e.g. /var -> /private/var on macOS) when
	// reporting worktree paths; resolve our expectation the same way.
	expectedDetached, err := filepath.EvalSymlinks(detachedPath)
	if err != nil {
		expectedDetached = detachedPath
	}

	// Find the detached worktree
	var foundDetached bool
	for _, wt := range worktrees {
		if wt.Path == expectedDetached {
			foundDetached = true
			if wt.Branch != "" {
				t.Errorf("Expected empty branch for detached HEAD, got %q", wt.Branch)
			}
			if wt.IsMain {
				t.Error("Detached worktree should not be marked as main")
			}
		}
	}
	if !foundDetached {
		t.Error("Expected to find detached worktree in listing")
	}
}

// TestParseWorktreeOutput_EdgeCases tests parseWorktreeOutput with edge cases.
func TestParseWorktreeOutput_EdgeCases(t *testing.T) {
	// Empty string input
	result := parseWorktreeOutput("")
	if len(result) != 0 {
		t.Errorf("Empty input: expected 0 worktrees, got %d", len(result))
	}

	// Single worktree (main only)
	singleOutput := "worktree /tmp/repo\nHEAD abc123\nbranch refs/heads/main\n\n"
	result = parseWorktreeOutput(singleOutput)
	if len(result) != 1 {
		t.Fatalf("Single worktree: expected 1 worktree, got %d", len(result))
	}
	if !result[0].IsMain {
		t.Error("Single worktree: expected IsMain to be true")
	}
	if result[0].Branch != "main" {
		t.Errorf("Single worktree: expected branch 'main', got %q", result[0].Branch)
	}
	if result[0].Path != "/tmp/repo" {
		t.Errorf("Single worktree: expected path '/tmp/repo', got %q", result[0].Path)
	}

	// Output without trailing newline
	noTrailingNewline := "worktree /tmp/repo\nHEAD abc123\nbranch refs/heads/main"
	result = parseWorktreeOutput(noTrailingNewline)
	if len(result) != 1 {
		t.Fatalf("No trailing newline: expected 1 worktree, got %d", len(result))
	}
	if !result[0].IsMain {
		t.Error("No trailing newline: expected IsMain to be true")
	}
	if result[0].Branch != "main" {
		t.Errorf("No trailing newline: expected branch 'main', got %q", result[0].Branch)
	}
}

// TestRemoveWorktree verifies that RemoveWorktree removes a worktree.
func TestRemoveWorktree(t *testing.T) {
	tmpDir := t.TempDir()
	initTestRepo(t, tmpDir)

	wtPath := filepath.Join(t.TempDir(), "removable-wt")
	if output, err := gittest.Command(t, tmpDir, "worktree", "add", wtPath, "-b", "removable").CombinedOutput(); err != nil {
		t.Fatalf("Failed to add worktree: %v\nOutput: %s", err, output)
	}

	// Verify worktree exists
	if _, err := os.Stat(wtPath); err != nil {
		t.Fatalf("Worktree should exist: %v", err)
	}

	// Remove it
	if err := RemoveWorktree(tmpDir, wtPath, false); err != nil {
		t.Fatalf("RemoveWorktree failed: %v", err)
	}

	// Verify directory is gone
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Error("Expected worktree directory to be removed")
	}
}

// TestRemoveWorktree_NotAGitRepo verifies error when path is not a git repo.
func TestRemoveWorktree_NotAGitRepo(t *testing.T) {
	err := RemoveWorktree(t.TempDir(), "/nonexistent", false)
	if err == nil {
		t.Error("Expected error for non-git repo")
	}
}

// TestDeleteBranch verifies that DeleteBranch removes a merged branch.
func TestDeleteBranch(t *testing.T) {
	tmpDir := t.TempDir()
	initTestRepo(t, tmpDir)

	// Create a branch at the same commit (effectively merged)
	if err := gittest.Command(t, tmpDir, "branch", "deletable-branch").Run(); err != nil {
		t.Fatalf("Failed to create branch: %v", err)
	}

	// Delete with safe mode (-d)
	if err := DeleteBranch(tmpDir, "deletable-branch", false); err != nil {
		t.Fatalf("DeleteBranch failed: %v", err)
	}

	// Verify branch is gone
	out, _ := gittest.Command(t, tmpDir, "branch").CombinedOutput()
	if strings.Contains(string(out), "deletable-branch") {
		t.Error("Branch should have been deleted")
	}
}

// TestDeleteBranch_NotAGitRepo verifies error when path is not a git repo.
func TestDeleteBranch_NotAGitRepo(t *testing.T) {
	err := DeleteBranch(t.TempDir(), "nonexistent", false)
	if err == nil {
		t.Error("Expected error for non-git repo")
	}
}

func TestParseWorktreeOutput_LockedAndReason(t *testing.T) {
	porcelain := `worktree /path/to/main
HEAD 1111111111111111111111111111111111111111
branch refs/heads/main

worktree /path/to/locked-no-reason
HEAD 2222222222222222222222222222222222222222
branch refs/heads/branch-a
locked

worktree /path/to/locked-with-reason
HEAD 3333333333333333333333333333333333333333
branch refs/heads/branch-b
locked added with --lock

worktree /path/to/locked-session
HEAD 4444444444444444444444444444444444444444
branch refs/heads/branch-c
locked session:test-session-123
`

	wts := parseWorktreeOutput(porcelain)
	if len(wts) != 4 {
		t.Fatalf("expected 4 worktrees, got %d", len(wts))
	}

	if wts[0].Locked || wts[0].LockReason != "" {
		t.Errorf("main worktree should not be locked: %+v", wts[0])
	}
	if !wts[1].Locked || wts[1].LockReason != "" {
		t.Errorf("locked-no-reason should be locked with empty reason: %+v", wts[1])
	}
	if !wts[2].Locked || wts[2].LockReason != "added with --lock" {
		t.Errorf("locked-with-reason should have reason 'added with --lock': %+v", wts[2])
	}
	if !wts[3].Locked || wts[3].LockReason != "session:test-session-123" {
		t.Errorf("locked-session should have reason 'session:test-session-123': %+v", wts[3])
	}
}

func TestLockAndUnlockWorktree(t *testing.T) {
	tmpDir := t.TempDir()
	initTestRepo(t, tmpDir)

	wtPath := filepath.Join(t.TempDir(), "wt-locked")
	if err := AddWorktreeWithOpts(tmpDir, wtPath, "feature-lock", WorktreeAddOptions{
		Lock:       true,
		LockReason: "session:test-session",
	}); err != nil {
		t.Fatalf("AddWorktreeWithOpts failed: %v", err)
	}

	wts, err := ListWorktrees(tmpDir)
	if err != nil {
		t.Fatalf("ListWorktrees failed: %v", err)
	}

	var found *Worktree
	for i := range wts {
		if strings.HasSuffix(wts[i].Path, "wt-locked") {
			found = &wts[i]
			break
		}
	}
	if found == nil {
		t.Fatal("wt-locked not found in ListWorktrees")
	}
	if !found.Locked || found.LockReason != "session:test-session" {
		t.Errorf("expected locked with session:test-session, got locked=%v reason=%q", found.Locked, found.LockReason)
	}

	// Unlocking should succeed and be idempotent
	if err := UnlockWorktree(tmpDir, wtPath); err != nil {
		t.Fatalf("UnlockWorktree failed: %v", err)
	}
	if err := UnlockWorktree(tmpDir, wtPath); err != nil {
		t.Fatalf("subsequent UnlockWorktree on unlocked tree should succeed idempotently: %v", err)
	}

	wtsAfter, err := ListWorktrees(tmpDir)
	if err != nil {
		t.Fatalf("ListWorktrees after unlock failed: %v", err)
	}
	for _, wt := range wtsAfter {
		if strings.HasSuffix(wt.Path, "wt-locked") {
			if wt.Locked {
				t.Errorf("worktree should be unlocked after UnlockWorktree: %+v", wt)
			}
			break
		}
	}

	// Relock with LockWorktree
	if err := LockWorktree(tmpDir, wtPath, "manual-lock"); err != nil {
		t.Fatalf("LockWorktree failed: %v", err)
	}
	wtsRelocked, err := ListWorktrees(tmpDir)
	if err != nil {
		t.Fatalf("ListWorktrees after relock failed: %v", err)
	}
	for _, wt := range wtsRelocked {
		if strings.HasSuffix(wt.Path, "wt-locked") {
			if !wt.Locked || wt.LockReason != "manual-lock" {
				t.Errorf("expected relocked with manual-lock, got locked=%v reason=%q", wt.Locked, wt.LockReason)
			}
			break
		}
	}
}

func TestIsExplicitPreserve(t *testing.T) {
	cases := []struct {
		reason string
		want   bool
	}{
		{"preserve", true},
		{"preserve: keep for debugging", true},
		{"PRESERVE-manual", true},
		{"keep", true},
		{"keep until review", true},
		{"hold", true},
		{"hold: repro", true},
		{"pin", true},
		{"manual", true},
		{"do-not-reap", true},
		{"do_not_reap", true},
		{"wip", true},
		{"wip: testing", true},
		{"added with --lock", false},
		{"session:vroom-overseer", false},
		{"safe-pr-owned:1234:build", false},
		{"", false},
		{"other reason", false},
	}

	for _, tc := range cases {
		got := IsExplicitPreserve(tc.reason)
		if got != tc.want {
			t.Errorf("IsExplicitPreserve(%q) = %v, want %v", tc.reason, got, tc.want)
		}
	}
}
