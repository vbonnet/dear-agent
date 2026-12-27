package validator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// failFirstScratch is a temporary folder that holds one test run at a time: a
// copy of the repository at one commit, and the run's own temporary files.
type failFirstScratch struct{ root string }

func newFailFirstScratch() (failFirstScratch, error) {
	// A short name, because Unix sockets that a test puts below it have to fit
	// in about 100 characters.
	root, err := os.MkdirTemp("", "wf-proof-")
	if err == nil {
		root, err = filepath.Abs(root)
	}
	if err != nil {
		return failFirstScratch{}, fmt.Errorf("fail-first proof: create scratch directory: %w", err)
	}
	return failFirstScratch{root: root}, nil
}

func (s failFirstScratch) repo() string { return filepath.Join(s.root, "repo") }
func (s failFirstScratch) temp() string { return filepath.Join(s.root, "tmp") }

func (s failFirstScratch) remove() {
	if err := removeTree(s.root); err != nil {
		fmt.Fprintf(os.Stderr, "⚠️  Could not remove %s: %v\n", s.root, err)
	}
}

// prepare throws away what the last run left and copies source at commit. With
// overlay set, the copy also gets HEAD's version of the test files it selects.
// The path stays the same between runs, so go can reuse its build cache.
func (s failFirstScratch) prepare(ctx context.Context, source failFirstSource, commit string, overlay func(string) bool) error {
	if err := errors.Join(removeTree(s.repo()), removeTree(s.temp())); err != nil {
		return fmt.Errorf("fail-first proof: empty %s: %w", s.root, err)
	}
	if err := os.Mkdir(s.temp(), 0o700); err != nil {
		return fmt.Errorf("fail-first proof: %w", err)
	}
	if _, err := failFirstGit(ctx, s.root, "clone", "--quiet", "--shared", "--no-checkout", "--origin=origin", "--", source.root, s.repo()); err != nil {
		return fmt.Errorf("fail-first proof: copy repository: %w", err)
	}
	if _, err := s.git(ctx, "checkout", "--quiet", "--force", "--detach", commit); err != nil {
		return NewValidationError(failFirstAction, fmt.Sprintf("Fail-first proof cannot check out %.12s: %v", commit, err),
			fmt.Sprintf("If %s is a partial clone or uses Git LFS, that commit's files may not be downloaded yet: check it out there once, then try again", source.root))
	}
	if overlay != nil {
		if err := s.overlayTestFiles(ctx, source, overlay); err != nil {
			return err
		}
	}
	// Otherwise a test that runs "git push origin" would push to source.
	if _, err := s.git(ctx, "remote", "remove", "origin"); err != nil {
		return fmt.Errorf("fail-first proof: detach the copy: %w", err)
	}
	return nil
}

// overlayTestFiles gives the base checkout HEAD's version of every wanted file
// that changed since the base, including removals: a helper that moved between
// test files would otherwise be declared twice. It commits the result, so that
// a test which looks at git status sees a clean tree on both sides.
func (s failFirstScratch) overlayTestFiles(ctx context.Context, source failFirstSource, wanted func(string) bool) error {
	changed, err := s.git(ctx, "diff", "--name-status", "--no-renames", "--no-relative", "-z", source.base, source.head)
	if err != nil {
		return fmt.Errorf("fail-first proof: list changed files: %w", err)
	}
	var copied, removed []string
	fields := strings.Split(changed, "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		switch path := fields[i+1]; {
		case !wanted(path):
		case fields[i] == "D":
			removed = append(removed, path)
		default:
			copied = append(copied, path)
		}
	}
	for _, step := range []struct{ command, paths []string }{
		{[]string{"checkout", "--quiet", source.head}, copied},
		{[]string{"rm", "--quiet", "--force"}, removed},
	} {
		for chunk := range slices.Chunk(step.paths, 200) {
			args := slices.Concat([]string{"--literal-pathspecs"}, step.command, []string{"--"}, chunk)
			if _, err := s.git(ctx, args...); err != nil {
				return fmt.Errorf("fail-first proof: put HEAD's test files on the base: %w", err)
			}
		}
	}
	if _, err := s.git(ctx, "-c", "user.name=wayfinder", "-c", "user.email=wayfinder@localhost", "-c", "commit.gpgSign=false",
		"commit", "--quiet", "--allow-empty", "--message=HEAD's test files on the base"); err != nil {
		return fmt.Errorf("fail-first proof: commit HEAD's test files on the base: %w", err)
	}
	return nil
}

// git runs git on the copy. Naming the repository stops git from searching for
// one: the scratch folder can lie inside a repository of the user's.
func (s failFirstScratch) git(ctx context.Context, args ...string) (string, error) {
	return failFirstGit(ctx, s.repo(), append([]string{"--git-dir=" + filepath.Join(s.repo(), ".git"), "--work-tree=" + s.repo()}, args...)...)
}

// testEnv is the environment of a test run. Its temporary files, go's own
// included, go into the scratch folder, and the git commands it runs stop
// searching for a repository there. A go.work file is looked up in the copy: one
// that the environment names is of the user's checkout, which isn't tested here.
func (s failFirstScratch) testEnv() []string {
	ceiling := s.root
	if inherited := os.Getenv("GIT_CEILING_DIRECTORIES"); inherited != "" {
		ceiling += string(os.PathListSeparator) + inherited
	}
	env := append(failFirstEnv(), "GIT_CEILING_DIRECTORIES="+ceiling)
	if os.Getenv("GOWORK") != "off" {
		env = append(env, "GOWORK=")
	}
	for _, name := range []string{"TMPDIR", "TMP", "TEMP", "GOTMPDIR"} { // Windows reads TMP and TEMP
		env = append(env, name+"="+s.temp())
	}
	return env
}

// removeTree is os.RemoveAll for a tree that can hold read-only directories,
// such as a module cache made by a test.
func removeTree(path string) error {
	if err := os.RemoveAll(path); err == nil {
		return nil
	}
	_ = filepath.WalkDir(path, func(name string, entry fs.DirEntry, _ error) error {
		if entry != nil && entry.IsDir() {
			_ = os.Chmod(name, 0o700) //nolint:gosec // a directory needs its execute bit
		}
		return nil
	})
	return os.RemoveAll(path)
}

// failFirstGit runs git in dir and returns its trimmed standard output. Hooks
// are off so that a global hooks path cannot act on the scratch copy, and so
// are git's background helpers, which could outlive it.
func failFirstGit(parent context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, failFirstGitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "maintenance.auto=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = failFirstEnv()
	cmd.WaitDelay = failFirstWaitDelay
	output, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return "", fmt.Errorf("%w: %s", err, bytes.TrimSpace(exit.Stderr))
		}
		return "", err
	}
	return strings.TrimSuffix(string(output), "\n"), nil
}

// failFirstEnv drops the variables that make git ignore the directory it runs
// in. A hook exports them, and with them set a checkout meant for the scratch
// copy would rewrite the user's worktree.
func failFirstEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_PREFIX",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE":
			return true
		}
		return false
	})
}
