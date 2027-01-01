package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// slimPatterns keep the files of the top folder, where a repository says what it
// is and how agents should work in it, and no folder.
var slimPatterns = []string{"/*", "!/*/"}

// IsSparse reports whether a worktree already leaves files out, because it was
// slimmed or because somebody set it up that way.
func IsSparse(worktreePath string) (bool, error) {
	out, err := slimCommand(worktreePath, "config", "--type=bool", "--get", "core.sparseCheckout").Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 { // not set
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read core.sparseCheckout in %s: %w", worktreePath, err)
	}
	return strconv.ParseBool(strings.TrimSpace(string(out)))
}

// CanSlim reports whether SlimWorktree has something to do in a worktree and
// loses nothing there. A deleted file whose deletion is not staged stands in the
// way: git would take it for one that it left out, and bring it back.
func CanSlim(worktreePath string) (bool, error) {
	if sparse, err := IsSparse(worktreePath); err != nil || sparse {
		return false, err
	}
	deleted, err := slimCommand(worktreePath, "ls-files", "--deleted", "-z").Output()
	if err != nil {
		return false, fmt.Errorf("list deleted files in %s: %w", worktreePath, err)
	}
	return len(deleted) == 0, nil
}

// SlimWorktree takes the files that git can bring back off the disk, apart from
// those in the top folder. Everything else stays where it is: files with changes
// that are not staged, untracked and ignored files, the index, and every commit. A
// change that is staged and nothing more stays in the index, and its file leaves
// the disk like a committed one. To get the files back:
//
//	git sparse-checkout disable
//
// Callers ask CanSlim first. The patterns are not in cone mode, in which git also
// deletes ignored files.
func SlimWorktree(worktreePath string) error {
	args := append([]string{"sparse-checkout", "set", "--no-cone"}, slimPatterns...)
	if out, err := slimCommand(worktreePath, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("git sparse-checkout in %s: %w: %s", worktreePath, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// LastEdit returns when the newest changed or untracked file of a worktree was
// written, and the zero time when there is none. A commit or a checkout shows in
// WorktreeActivity, while work that is not committed yet shows only here.
func LastEdit(worktreePath string) (time.Time, error) {
	out, err := slimCommand(worktreePath, "--no-optional-locks", "status", "--porcelain=v1", "-z",
		"--untracked-files=all", "--no-renames").Output()
	if err != nil {
		return time.Time{}, fmt.Errorf("git status in %s: %w", worktreePath, err)
	}
	var latest time.Time
	for entry := range strings.SplitSeq(string(out), "\x00") {
		if len(entry) < 4 { // "XY path", and an empty string after the last one
			continue
		}
		info, err := os.Lstat(filepath.Join(worktreePath, entry[3:]))
		if errors.Is(err, fs.ErrNotExist) { // a deletion leaves no time
			continue
		}
		if err != nil {
			return time.Time{}, fmt.Errorf("stat changed file: %w", err)
		}
		if info.ModTime().After(latest) {
			latest = info.ModTime()
		}
	}
	return latest, nil
}

// slimCommand starts git in the worktree itself. A hook of another repository can
// start a sweep, and the repository its environment names must not answer here.
func slimCommand(worktreePath string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(context.Background(), "git", append([]string{"-C", worktreePath}, args...)...)
	for _, entry := range os.Environ() {
		switch name, _, _ := strings.Cut(entry, "="); name {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_PREFIX":
		default:
			cmd.Env = append(cmd.Env, entry)
		}
	}
	return cmd
}
