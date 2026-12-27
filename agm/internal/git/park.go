package git

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// ParkedRefPrefix is where ParkWorktree keeps what a removed worktree held.
// The refs are ordinary local refs outside refs/heads, so they show up in no
// branch list and are not pushed by `git push` or `git push --all`.
const ParkedRefPrefix = "refs/agm/parked/"

// MaxParkedBytes is the most uncommitted content ParkWorktree copies into the
// object store. Above it, parking would move the space instead of freeing it.
const MaxParkedBytes = 200 << 20

// maxDroppedPaths bounds the list of ignored files in a parked commit message.
const maxDroppedPaths = 200

// ErrCannotPark is wrapped by every refusal, so that callers can tell "this
// worktree must stay" from a failure to look at it.
var ErrCannotPark = errors.New("worktree cannot be parked")

// UncommittedActivity returns the newest modification time among the changed
// and untracked files of a worktree, and the zero time when it is clean. Work
// that is never committed leaves no other trace of when it happened.
func UncommittedActivity(worktreePath string) (time.Time, error) {
	files, err := uncommittedFiles(worktreePath)
	if err != nil {
		return time.Time{}, err
	}
	var latest time.Time
	for _, f := range files {
		info, err := os.Lstat(filepath.Join(worktreePath, f))
		if errors.Is(err, fs.ErrNotExist) {
			continue // a deleted file has no time of its own
		}
		if err != nil {
			return time.Time{}, fmt.Errorf("stat %s: %w", f, err)
		}
		if info.ModTime().After(latest) {
			latest = info.ModTime()
		}
	}
	return latest, nil
}

// ParkWorktree saves everything in a worktree that exists nowhere else, so that
// its folder can be removed without losing work. It changes neither the
// worktree nor its index.
//
// Uncommitted and untracked files become one commit on top of HEAD. A detached
// HEAD is kept as it is. The result is stored under ParkedRefPrefix and
// returned; ref is empty when there was nothing to save, because the checked-out
// branch already keeps its commits. To get the work back:
//
//	git worktree add --detach <folder> <ref>
//
// It refuses, with ErrCannotPark, whatever git would not save in full: another
// repository inside the folder, local settings or keys that git ignores, and
// more than MaxParkedBytes.
func ParkWorktree(worktreePath, name string) (ref string, err error) {
	if err := CheckParkable(worktreePath); err != nil {
		return "", err
	}
	head, err := gitLine(worktreePath, nil, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", err
	}
	files, err := uncommittedFiles(worktreePath)
	if err != nil {
		return "", err
	}
	keep := head
	if len(files) > 0 {
		if keep, err = commitUncommitted(worktreePath, head, name); err != nil {
			return "", err
		}
	} else if kept, err := headIsKept(worktreePath); err != nil || kept {
		return "", err
	}

	ref = ParkedRefPrefix + refSafe(name) + "-" + keep[:12]
	if _, err := gitLine(worktreePath, nil, "update-ref", ref, keep); err != nil {
		return "", err
	}
	return ref, nil
}

// headIsKept reports whether HEAD stays reachable without the worktree: it is on
// a branch, or its commit is already part of the base branch.
func headIsKept(worktreePath string) (bool, error) {
	branch, err := gitLine(worktreePath, nil, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil || branch != "HEAD" {
		return err == nil, err
	}
	base := ResolveBaseRef(worktreePath)
	if base == "" {
		return false, nil
	}
	return IsAncestor(worktreePath, "HEAD", base)
}

// commitUncommitted writes the working tree as a commit through an index of its
// own, then checks the result against the files on disk.
func commitUncommitted(worktreePath, head, name string) (string, error) {
	tmp, err := os.MkdirTemp("", "agm-park-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	// Start from a copy of the worktree's own index, which knows the files a
	// sparse checkout leaves out. An empty index would record them as deleted.
	index, err := gitLine(worktreePath, nil, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return "", err
	}
	content, err := os.ReadFile(index)
	if err != nil {
		return "", fmt.Errorf("read worktree index: %w", err)
	}
	private := filepath.Join(tmp, "index")
	if err := os.WriteFile(private, content, 0o600); err != nil { //nolint:gosec // inside the folder made above
		return "", err
	}
	env := []string{"GIT_INDEX_FILE=" + private}
	if _, err := gitLine(worktreePath, env, "add", "--all"); err != nil {
		return "", err
	}
	tree, err := gitLine(worktreePath, env, "write-tree")
	if err != nil {
		return "", err
	}
	// A repository inside the folder is recorded as a bare pointer to a commit
	// that only that repository has.
	added, err := gitOutput(worktreePath, env, "diff-index", "--cached", "--raw", "-z", head)
	if err != nil {
		return "", err
	}
	if bytes.Contains(added, []byte(" 160000 ")) {
		return "", fmt.Errorf("%w: another repository inside it has changes", ErrCannotPark)
	}
	// Something may have written to the folder in the meantime.
	if _, err := gitLine(worktreePath, env, "diff-files", "--quiet"); err != nil {
		return "", fmt.Errorf("%w: it changed while it was being saved", ErrCannotPark)
	}
	if rest, err := gitOutput(worktreePath, env, "ls-files", "--others", "--exclude-standard", "-z"); err != nil {
		return "", err
	} else if len(rest) > 0 {
		return "", fmt.Errorf("%w: it changed while it was being saved", ErrCannotPark)
	}

	message, err := parkedMessage(worktreePath, name)
	if err != nil {
		return "", err
	}
	identity := []string{
		"GIT_AUTHOR_NAME=agm", "GIT_AUTHOR_EMAIL=agm@localhost",
		"GIT_COMMITTER_NAME=agm", "GIT_COMMITTER_EMAIL=agm@localhost",
	}
	return gitLine(worktreePath, identity, "-c", "commit.gpgSign=false",
		"commit-tree", tree, "-p", head, "-m", message)
}

func parkedMessage(worktreePath, name string) (string, error) {
	ignored, err := ignoredPaths(worktreePath)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Uncommitted work from the worktree %s\n\nSaved by agm before it removed the folder.\n", name)
	if len(ignored) == 0 {
		return b.String(), nil
	}
	b.WriteString("\nNot saved, because the repository ignores them:\n")
	for i, p := range ignored {
		if i == maxDroppedPaths {
			fmt.Fprintf(&b, "  and %d more\n", len(ignored)-i)
			break
		}
		fmt.Fprintf(&b, "  %s\n", p)
	}
	return b.String(), nil
}

// CheckParkable returns why ParkWorktree would refuse this worktree, or nil. It
// changes nothing.
func CheckParkable(worktreePath string) error {
	ignored, err := gitOutput(worktreePath, nil, "ls-files", "--others", "--ignored", "--exclude-standard", "-z")
	if err != nil {
		return err
	}
	for _, p := range splitNUL(ignored) {
		if isLocalSecretOrSetting(p) {
			return fmt.Errorf("%w: it holds %s, which git ignores and cannot save", ErrCannotPark, p)
		}
	}
	nested, err := hasNestedRepository(worktreePath)
	if err != nil {
		return err
	}
	if nested != "" {
		return fmt.Errorf("%w: it holds another repository, %s", ErrCannotPark, nested)
	}

	files, err := uncommittedFiles(worktreePath)
	if err != nil {
		return err
	}
	var total int64
	for _, f := range files {
		if info, err := os.Lstat(filepath.Join(worktreePath, f)); err == nil && info.Mode().IsRegular() {
			total += info.Size()
		}
	}
	if total > MaxParkedBytes {
		return fmt.Errorf("%w: %d MiB of uncommitted files is more than the %d MiB limit",
			ErrCannotPark, total>>20, int64(MaxParkedBytes)>>20)
	}
	return nil
}

// rebuiltFolders are filled by package managers and build tools. The keys and
// settings in them are fixtures that come back with the next install.
var rebuiltFolders = []string{
	"node_modules", "vendor", ".venv", "venv", "site-packages", "__pycache__", "target", ".cache",
}

// isLocalSecretOrSetting reports whether an ignored path is the kind a person
// makes by hand and cannot rebuild. Ignored files are otherwise build output
// and caches.
func isLocalSecretOrSetting(path string) bool {
	parts := strings.Split(filepath.ToSlash(path), "/")
	base := parts[len(parts)-1]
	for _, folder := range parts[:len(parts)-1] {
		if slices.Contains(rebuiltFolders, folder) {
			return false
		}
	}
	if base == ".env" || base == ".envrc" || strings.HasPrefix(base, ".env.") {
		return true
	}
	switch filepath.Ext(base) {
	case ".pem", ".key", ".p12", ".pfx", ".kdbx", ".tfvars", ".tfstate":
		return true
	}
	return strings.HasPrefix(base, "credentials") || strings.HasPrefix(base, "id_rsa") ||
		strings.HasPrefix(base, "id_ed25519")
}

// hasNestedRepository returns the first folder below the root that has git
// metadata of its own, tracked submodules included.
func hasNestedRepository(root string) (string, error) {
	var found string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" && filepath.Dir(path) != filepath.Clean(root) {
			rel, relErr := filepath.Rel(root, filepath.Dir(path))
			if relErr != nil {
				return relErr
			}
			found = rel
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("look for repositories inside %s: %w", root, err)
	}
	return found, nil
}

// uncommittedFiles lists changed and untracked files, one by one even where a
// whole folder is new.
func uncommittedFiles(worktreePath string) ([]string, error) {
	changed, err := gitOutput(worktreePath, nil, "diff", "--name-only", "--no-renames", "-z", "HEAD")
	if err != nil {
		return nil, err
	}
	untracked, err := gitOutput(worktreePath, nil, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	return append(splitNUL(changed), splitNUL(untracked)...), nil
}

func ignoredPaths(worktreePath string) ([]string, error) {
	out, err := gitOutput(worktreePath, nil, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return nil, err
	}
	return splitNUL(out), nil
}

func splitNUL(out []byte) []string {
	var parts []string
	for p := range strings.SplitSeq(string(out), "\x00") {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return parts
}

// refSafe maps a worktree name onto characters git accepts in a ref name.
func refSafe(name string) string {
	safe := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		}
		return '-'
	}, name)
	if safe = strings.Trim(safe, "-"); safe == "" {
		return "worktree"
	}
	return safe
}

func gitLine(dir string, env []string, args ...string) (string, error) {
	out, err := gitOutput(dir, env, args...)
	return strings.TrimSpace(string(out)), err
}

func gitOutput(dir string, env []string, args ...string) ([]byte, error) {
	// Optional locks would rewrite the index of a worktree this only reads.
	cmd := exec.Command("git", append([]string{"--no-optional-locks", "-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s in %s: %w: %s", args[0], dir, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
