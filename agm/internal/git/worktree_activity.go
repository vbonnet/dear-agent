package git

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// WorktreeActivity returns when a linked worktree was last created, checked out
// or committed in.
//
// It reads timestamps git itself writes at those moments and nothing that a
// read refreshes. The index is left out on purpose: `git status` rewrites it, so
// a periodic sweep would keep every worktree it looks at looking busy.
//
// On any error it returns (zero, err); callers must not read that as idle. A
// missing reflog is one: with reflogs off, a commit on a branch changes nothing
// that belongs to the worktree, so its last use is unknown.
func WorktreeActivity(worktreePath string) (time.Time, error) {
	link := filepath.Join(worktreePath, ".git")
	content, err := os.ReadFile(link)
	if err != nil {
		return time.Time{}, fmt.Errorf("read worktree link: %w", err)
	}
	gitDir, ok := strings.CutPrefix(strings.TrimSpace(string(content)), "gitdir: ")
	if !ok {
		return time.Time{}, fmt.Errorf("%s is not a linked-worktree file", link)
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(worktreePath, gitDir)
	}

	created, err := os.Stat(link)
	if err != nil {
		return time.Time{}, fmt.Errorf("stat worktree link: %w", err)
	}
	head, err := os.Stat(filepath.Join(gitDir, "HEAD")) //nolint:gosec // only stats the folder git links to
	if err != nil {
		return time.Time{}, fmt.Errorf("stat worktree HEAD: %w", err)
	}
	latest := created.ModTime()
	if head.ModTime().After(latest) {
		latest = head.ModTime()
	}
	// The reflog is the one file here that moves with every commit.
	reflog, err := os.Stat(filepath.Join(gitDir, "logs", "HEAD")) //nolint:gosec // only stats the folder git links to
	if err != nil {
		return time.Time{}, fmt.Errorf("stat worktree reflog: %w", err)
	}
	if reflog.ModTime().After(latest) {
		latest = reflog.ModTime()
	}
	return latest, nil
}
