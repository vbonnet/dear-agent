package git

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// IgnoredFileToKeep returns the first git-ignored file in a worktree that no
// install, build or test run would bring back, or "" when there is none.
//
// `git worktree remove` deletes ignored files without a word, and a clean status
// does not mention them. "Ignored" only says that a file does not belong in the
// repository, not that nobody wants it: settings, keys and the state of real
// infrastructure are ignored too.
func IgnoredFileToKeep(worktreePath string) (string, error) {
	// Optional locks would rewrite the index of a worktree this only reads.
	cmd := exec.CommandContext(context.Background(), "git", "--no-optional-locks", "-C", worktreePath,
		"ls-files", "--others", "--ignored", "--exclude-standard", "-z")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("list ignored files in %s: %w: %s", worktreePath, err, strings.TrimSpace(stderr.String()))
	}
	for path := range strings.SplitSeq(string(out), "\x00") {
		if path != "" && !comesBack(worktreePath, path) {
			return path, nil
		}
	}
	return "", nil
}

// installedFolders are filled by package managers. Keys and settings in them are
// fixtures of other projects.
var installedFolders = []string{
	"node_modules", "vendor", ".venv", "venv", "site-packages", "__pycache__",
	".cache", ".pytest_cache", ".mypy_cache", ".ruff_cache",
}

// builtFolders are filled by this project's own build, which someone may also
// have given settings.
var builtFolders = []string{"target", ".next", "bin", "dist", "build", "coverage"}

func comesBack(worktreePath, path string) bool {
	folders := strings.Split(filepath.ToSlash(filepath.Dir(path)), "/")
	in := func(known []string) bool {
		return slices.ContainsFunc(folders, func(f string) bool { return slices.Contains(known, f) })
	}
	switch {
	case in(installedFolders), filepath.Base(path) == ".DS_Store":
		return true
	case in(builtFolders):
		return !holdsSettings(path)
	default:
		return isBuildOutput(filepath.Join(worktreePath, path))
	}
}

func holdsSettings(path string) bool {
	base := filepath.Base(path)
	return strings.HasPrefix(base, ".env") || strings.Contains(base, ".tfstate") || strings.Contains(base, ".tfvars")
}

// isBuildOutput recognizes what compilers, test runners and loggers write, by
// extension and, for a program with no extension, by its first bytes.
func isBuildOutput(path string) bool {
	switch filepath.Ext(path) {
	case ".log", ".out", ".test", ".prof", ".pyc", ".o", ".a", ".so", ".dylib", ".class", ".tmp":
		return true
	}
	// Opening a link or a pipe could wait forever for the other end.
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	magic := make([]byte, 4)
	if _, err := io.ReadFull(f, magic); err != nil {
		return false
	}
	switch string(magic) {
	case "\x7fELF", "\xcf\xfa\xed\xfe", "\xce\xfa\xed\xfe", "\xca\xfe\xba\xbe": // ELF and Mach-O
		return true
	}
	return false
}
