package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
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

// UncommittedActivity returns the newest modification time among the files of a
// worktree that ParkWorktree would save, every folder above them, and the index
// when something is staged. It returns the zero time when there is nothing.
// Work that is never committed leaves no other trace of when it happened.
func UncommittedActivity(worktreePath string) (time.Time, error) {
	files, err := uncommittedFiles(worktreePath)
	if err != nil {
		return time.Time{}, err
	}
	ignored, err := sortIgnored(worktreePath, nil)
	if err != nil {
		return time.Time{}, err
	}
	var latest time.Time
	// Staging an old file is work too, and only the index remembers when.
	staged, err := stagedFiles(worktreePath)
	if err != nil {
		return time.Time{}, err
	}
	if len(staged) > 0 {
		index, err := indexPath(worktreePath)
		if err != nil {
			return time.Time{}, err
		}
		info, err := os.Stat(index)
		if err != nil {
			return time.Time{}, fmt.Errorf("stat worktree index: %w", err)
		}
		latest = info.ModTime()
	}
	seen := map[string]bool{}
	for _, f := range slices.Concat(files, ignored.save) {
		t, err := newestOnPath(worktreePath, f, seen)
		if err != nil {
			return time.Time{}, fmt.Errorf("stat %s: %w", f, err)
		}
		if t.After(latest) {
			latest = t
		}
	}
	return latest, nil
}

// newestOnPath returns the newest modification time of a file and the folders
// above it, up to the root. What is moved or copied here can keep an old time,
// a whole folder as well, and what is deleted leaves none. Both change the
// folder it happened in. Paths in seen are skipped, and those it looks at are
// added.
func newestOnPath(root, name string, seen map[string]bool) (time.Time, error) {
	var latest time.Time
	for ; !seen[name]; name = filepath.Dir(name) {
		seen[name] = true
		info, err := os.Lstat(filepath.Join(root, name))
		switch {
		case err == nil:
			if t := info.ModTime(); t.After(latest) {
				latest = t
			}
		// ENOTDIR: a file has taken the place of a folder on the way.
		case name != "." && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)):
		default:
			return time.Time{}, err
		}
	}
	return latest, nil
}

// ParkWorktree saves everything in a worktree that exists nowhere else, so that
// its folder can be removed without losing work. It changes neither the
// worktree nor its index.
//
// Uncommitted and untracked files become one commit on top of HEAD, together
// with ignored files that are neither build output nor secrets. Staged content
// that differs from the file on disk is kept as that commit's second parent, the
// way git stash does it. A detached HEAD is kept as it is. The result is stored under ParkedRefPrefix and
// returned; ref is empty when there was nothing to save, because the checked-out
// branch already keeps its commits. To get the work back:
//
//	git worktree add --detach <folder> <ref>
//
// It refuses, with ErrCannotPark, whatever should not or cannot be saved:
// another repository inside the folder, ignored files that hold secrets, an
// operation git waits to continue, files whose changes git hides, and more than
// MaxParkedBytes of files. What is written to the folder after the last look at
// it is not in the ref, so callers make sure first that nothing uses it.
func ParkWorktree(worktreePath, name string) (ref string, err error) {
	if err := CheckParkable(worktreePath); err != nil {
		return "", err
	}
	before, err := readGitState(worktreePath)
	if err != nil {
		return "", err
	}
	keep, err := commitToKeep(worktreePath, before, name)
	if err != nil {
		return "", err
	}
	// A commit or a `git add` in the meantime changes no file on disk, so only
	// git's own state shows it.
	after, err := readGitState(worktreePath)
	if err != nil {
		return "", err
	}
	if !before.equal(after) {
		return "", errChangedMeanwhile
	}
	if keep == "" {
		return "", nil
	}

	ref = ParkedRefPrefix + refSafe(name) + "-" + keep[:12]
	if _, err := gitLine(worktreePath, nil, "update-ref", ref, keep); err != nil {
		return "", err
	}
	return ref, nil
}

var errChangedMeanwhile = fmt.Errorf("%w: it changed while it was being saved", ErrCannotPark)

// gitState is what git keeps about a worktree outside its folder, and deletes
// with it.
type gitState struct {
	head   string // the commit
	branch string // the full name of the branch, or "HEAD"
	index  []byte
	// indexTime belongs to the index as much as its bytes do. A file written in
	// the same second as the index may have changed without a trace in either,
	// and git then compares the content. See copyIndex.
	indexTime time.Time
}

func (s gitState) equal(other gitState) bool {
	return s.head == other.head && s.branch == other.branch && bytes.Equal(s.index, other.index)
}

func readGitState(worktreePath string) (gitState, error) {
	var s gitState
	var err error
	if s.head, err = gitLine(worktreePath, nil, "rev-parse", "--verify", "HEAD^{commit}"); err != nil {
		return s, err
	}
	if s.branch, err = gitLine(worktreePath, nil, "rev-parse", "--symbolic-full-name", "HEAD"); err != nil {
		return s, err
	}
	path, err := indexPath(worktreePath)
	if err != nil {
		return s, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return s, fmt.Errorf("stat worktree index: %w", err)
	}
	s.indexTime = info.ModTime()
	if s.index, err = os.ReadFile(path); err != nil {
		return s, fmt.Errorf("read worktree index: %w", err)
	}
	return s, nil
}

// copyIndex writes the index with the time it had. With a later one, git would
// trust its record of a file that was staged and then edited within a second to
// the same length, and the save would hold the staged content only.
func (s gitState) copyIndex(to string) error {
	if err := os.WriteFile(to, s.index, 0o600); err != nil {
		return err
	}
	return os.Chtimes(to, s.indexTime, s.indexTime)
}

// commitToKeep returns the commit that holds what exists only in the worktree,
// or "" when the checked-out branch already keeps everything.
func commitToKeep(worktreePath string, state gitState, name string) (string, error) {
	files, err := uncommittedFiles(worktreePath)
	if err != nil {
		return "", err
	}
	ignored, err := sortIgnored(worktreePath, nil)
	if err != nil {
		return "", err
	}
	if ignored.secret != "" { // made after CheckParkable looked
		return "", errChangedMeanwhile
	}
	if len(files)+len(ignored.save) > 0 {
		return commitUncommitted(worktreePath, state, name, ignored)
	}
	kept, err := headIsKept(worktreePath)
	if err != nil || kept {
		return "", err
	}
	return state.head, nil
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
// own, then checks the result against the files on disk. That index starts as the
// worktree's, which knows the files a sparse checkout leaves out. An empty one
// would record them as deleted.
func commitUncommitted(worktreePath string, state gitState, name string, ignored ignoredFiles) (string, error) {
	head := state.head
	// Dated by the work and not by the clock, so that saving the same work again,
	// after its folder could not be removed, gives the same commit and ref.
	date, err := UncommittedActivity(worktreePath)
	if err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp("", "agm-park-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	private := filepath.Join(tmp, "index")
	if err := state.copyIndex(private); err != nil {
		return "", err
	}
	env := []string{"GIT_INDEX_FILE=" + private}
	// Taken before the files on disk go in, which replaces what was staged.
	staged, err := gitLine(worktreePath, env, "write-tree")
	if err != nil {
		return "", fmt.Errorf("%w: its index cannot be saved, as during an unresolved merge: %w", ErrCannotPark, err)
	}
	if _, err := gitLine(worktreePath, env, "add", "--all", "--sparse"); err != nil {
		return "", err
	}
	if err := addIgnored(worktreePath, env, ignored.save); err != nil {
		return "", err
	}
	tree, err := gitLine(worktreePath, env, "write-tree")
	if err != nil {
		return "", err
	}
	if err := verifySaved(worktreePath, env, head); err != nil {
		return "", err
	}

	parents := []string{"-p", head}
	headTree, err := gitLine(worktreePath, nil, "rev-parse", head+"^{tree}")
	if err != nil {
		return "", err
	}
	if staged != headTree && staged != tree {
		index, err := commitTree(worktreePath, staged, date, "Staged content of the worktree "+name, "-p", head)
		if err != nil {
			return "", err
		}
		parents = append(parents, "-p", index)
	}
	return commitTree(worktreePath, tree, date, parkedMessage(name, ignored.drop), parents...)
}

func indexPath(worktreePath string) (string, error) {
	return gitLine(worktreePath, nil, "rev-parse", "--path-format=absolute", "--git-path", "index")
}

// verifySaved compares the index in env with the files on disk.
func verifySaved(worktreePath string, env []string, head string) error {
	// A repository inside the folder is recorded as a bare pointer to a commit
	// that only that repository has.
	if err := checkRepositoryLinks(worktreePath, env, head); err != nil {
		return err
	}
	// Something may have written to the folder in the meantime.
	if _, err := gitLine(worktreePath, env, "diff-files", "--quiet"); err != nil {
		return errChangedMeanwhile
	}
	rest, err := gitOutput(worktreePath, env, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return err
	}
	ignored, err := sortIgnored(worktreePath, env)
	if err != nil {
		return err
	}
	if len(rest)+len(ignored.save)+len(ignored.secret) > 0 {
		return errChangedMeanwhile
	}
	return nil
}

func checkRepositoryLinks(worktreePath string, env []string, head string) error {
	changes, err := stagedChanges(worktreePath, env, head)
	if err != nil {
		return err
	}
	for _, c := range changes {
		if c.mode == repositoryLinkMode {
			return fmt.Errorf("%w: another repository inside it has changes", ErrCannotPark)
		}
	}
	return nil
}

// Modes that git gives an entry which is no file.
const (
	repositoryLinkMode = "160000"
	deletedMode        = "000000"
)

// stagedChange is a path whose entry in the index differs from a commit.
type stagedChange struct {
	mode, object, path string // as they are in the index
}

func stagedChanges(worktreePath string, env []string, head string) ([]stagedChange, error) {
	out, err := gitOutput(worktreePath, env, "diff-index", "--cached", "--raw", "--no-renames", "-z", head)
	if err != nil {
		return nil, err
	}
	var changes []stagedChange
	// With rename detection off each raw record has one metadata field
	// and one path. A filename can contain any byte except NUL.
	for len(out) > 0 {
		meta, rest, ok := bytes.Cut(out, []byte{0})
		fields := strings.Fields(string(meta))
		if !ok || len(fields) != 5 {
			return nil, fmt.Errorf("%w: malformed diff metadata", ErrCannotPark)
		}
		path, next, ok := bytes.Cut(rest, []byte{0})
		if !ok {
			return nil, fmt.Errorf("%w: missing diff path", ErrCannotPark)
		}
		changes = append(changes, stagedChange{mode: fields[1], object: fields[3], path: string(path)})
		out = next
	}
	return changes, nil
}

func commitTree(worktreePath, tree string, date time.Time, message string, parents ...string) (string, error) {
	when := fmt.Sprintf("@%d +0000", date.Unix())
	identity := []string{
		"GIT_AUTHOR_DATE=" + when, "GIT_COMMITTER_DATE=" + when,
		"GIT_AUTHOR_NAME=agm", "GIT_AUTHOR_EMAIL=agm@localhost",
		"GIT_COMMITTER_NAME=agm", "GIT_COMMITTER_EMAIL=agm@localhost",
	}
	args := append([]string{"-c", "commit.gpgSign=false", "commit-tree", tree, "-m", message}, parents...)
	return gitLine(worktreePath, identity, args...)
}

// addIgnored stages ignored files by their literal names.
func addIgnored(worktreePath string, env, files []string) error {
	if len(files) == 0 {
		return nil
	}
	list, err := os.CreateTemp("", "agm-park-paths-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(list.Name()) }()
	_, err = list.WriteString(strings.Join(files, "\x00"))
	if err := errors.Join(err, list.Close()); err != nil {
		return err
	}
	_, err = gitLine(worktreePath, env, "--literal-pathspecs", "add", "--force", "--sparse",
		"--pathspec-from-file="+list.Name(), "--pathspec-file-nul")
	return err
}

func parkedMessage(name string, dropped []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Uncommitted work from the worktree %s\n\nSaved by agm before it removed the folder.\n", name)
	if len(dropped) == 0 {
		return b.String()
	}
	b.WriteString("\nNot saved, because they are ignored build output:\n")
	for i, p := range dropped {
		if i == maxDroppedPaths {
			fmt.Fprintf(&b, "  and %d more\n", len(dropped)-i)
			break
		}
		fmt.Fprintf(&b, "  %s\n", p)
	}
	return b.String()
}

// CheckParkable returns why ParkWorktree would refuse this worktree, or nil. It
// changes nothing.
func CheckParkable(worktreePath string) error {
	nested, err := hasNestedRepository(worktreePath)
	if err != nil {
		return err
	}
	if nested != "" {
		return fmt.Errorf("%w: it holds another repository, %s", ErrCannotPark, nested)
	}
	if err := checkGitState(worktreePath); err != nil {
		return err
	}
	ignored, err := sortIgnored(worktreePath, nil)
	if err != nil {
		return err
	}
	if ignored.secret != "" {
		return fmt.Errorf("%w: it holds %s, an ignored file that may have secrets in it", ErrCannotPark, ignored.secret)
	}
	files, err := uncommittedFiles(worktreePath)
	if err != nil {
		return err
	}
	// Removing a tracked file from the index can also make it ignored.
	// Count its on-disk copy once even if both lists mention it.
	paths := slices.Concat(files, ignored.save)
	slices.Sort(paths)
	var total int64
	for _, f := range slices.Compact(paths) {
		info, err := os.Lstat(filepath.Join(worktreePath, f))
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			continue // deleted, including when a file now occupies an ancestor
		}
		if err != nil {
			return fmt.Errorf("size of %s: %w", f, err)
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
	}
	staged, err := stagedOnlyBytes(worktreePath)
	if err != nil {
		return err
	}
	total += staged
	if total > MaxParkedBytes {
		const mib = 1 << 20
		return fmt.Errorf("%w: %d MiB of uncommitted files is more than the %d MiB limit",
			ErrCannotPark, (total+mib-1)/mib, MaxParkedBytes/mib)
	}
	return nil
}

// stagedOnlyBytes returns the size of the staged content that the files on disk
// no longer have. ParkWorktree saves it beside them.
func stagedOnlyBytes(worktreePath string) (int64, error) {
	staged, err := stagedChanges(worktreePath, nil, "HEAD")
	if err != nil || len(staged) == 0 {
		return 0, err
	}
	// A chmod can change the saved mode without adding a second blob.
	// Ignore the executable bit for this content comparison only.
	out, err := gitOutput(worktreePath, nil, "-c", "core.fileMode=false", "diff", "--name-only", "--no-renames", "-z")
	if err != nil {
		return 0, err
	}
	differs := map[string]bool{}
	for _, f := range splitNUL(out) {
		differs[f] = true
	}
	objects := map[string]bool{}
	for _, c := range staged {
		if differs[c.path] && c.mode != deletedMode {
			objects[c.object] = true
		}
	}
	if len(objects) == 0 {
		return 0, nil
	}
	list := strings.Join(slices.Sorted(maps.Keys(objects)), "\n") + "\n"
	out, err = gitWithInput(worktreePath, nil, strings.NewReader(list), "cat-file", "--batch-check=%(objectsize)")
	if err != nil {
		return 0, err
	}
	var total int64
	for line := range strings.FieldsSeq(string(out)) {
		size, err := strconv.ParseInt(line, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("size of staged content in %s: git says %q", worktreePath, out)
		}
		total += size
	}
	return total, nil
}

// unfinishedOperations are what git keeps in a worktree's own metadata while a
// command waits to be continued. Some of it exists nowhere else, such as the
// changes that `git rebase --autostash` put aside.
var unfinishedOperations = map[string]string{
	"rebase-merge": "rebase", "rebase-apply": "rebase", "MERGE_HEAD": "merge",
	"CHERRY_PICK_HEAD": "cherry-pick", "REVERT_HEAD": "revert", "sequencer": "cherry-pick or revert",
	"BISECT_LOG": "bisect",
}

// checkGitState refuses a worktree whose git state says that a commit of the
// files on disk would not hold everything.
func checkGitState(worktreePath string) error {
	gitDir, err := gitLine(worktreePath, nil, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(unfinishedOperations)) {
		if _, err := os.Lstat(filepath.Join(gitDir, name)); err == nil {
			return fmt.Errorf("%w: it is in the middle of a %s", ErrCannotPark, unfinishedOperations[name])
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if _, err := gitLine(worktreePath, nil, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err != nil {
		return fmt.Errorf("%w: its HEAD is not a commit", ErrCannotPark)
	}
	unmerged, err := gitOutput(worktreePath, nil, "ls-files", "--unmerged", "-z")
	if err != nil {
		return err
	}
	if len(unmerged) > 0 {
		return fmt.Errorf("%w: it has unresolved merge conflicts", ErrCannotPark)
	}
	if err := checkRepositoryLinks(worktreePath, nil, "HEAD"); err != nil {
		return err
	}

	return checkHiddenChanges(worktreePath)
}

func checkHiddenChanges(worktreePath string) error {
	// -v marks assume-unchanged files in lower case and skip-worktree ones with
	// an S. Git reports neither as changed, whatever is on disk.
	tagged, err := gitOutput(worktreePath, nil, "ls-files", "-v", "-z")
	if err != nil {
		return err
	}
	for _, entry := range splitNUL(tagged) {
		tag, name, _ := strings.Cut(entry, " ")
		if tag != "S" && tag == strings.ToUpper(tag) {
			continue
		}
		// An absent skip-worktree entry is normal in a sparse checkout.
		// A missing assume-unchanged file can be an unrecorded deletion.
		_, err := os.Lstat(filepath.Join(worktreePath, name))
		if tag == "S" && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: inspect hidden path %s: %w", ErrCannotPark, name, err)
		}
		return fmt.Errorf("%w: git was told not to look at changes to %s", ErrCannotPark, name)
	}
	return nil
}

// ignoredFiles divides what git ignores in a worktree by what parking does with
// it. Anything not known to be build output is saved, because "ignored" only
// says that it does not belong in the repository, not that nobody wants it.
type ignoredFiles struct {
	save   []string
	drop   []string // build output; folders of it are named once
	secret string   // the first file that may hold secrets, which git must not store
}

// sortIgnored looks at the ignored files that the index in env does not hold.
func sortIgnored(worktreePath string, env []string) (ignoredFiles, error) {
	out, err := gitOutput(worktreePath, env, "ls-files", "--others", "--ignored", "--exclude-standard", "-z")
	if err != nil {
		return ignoredFiles{}, err
	}
	var files ignoredFiles
	for _, p := range splitNUL(out) {
		folder := rebuiltFolder(p)
		switch {
		case folder != "":
			if !slices.Contains(files.drop, folder) {
				files.drop = append(files.drop, folder)
			}
		case mayHoldSecrets(p):
			if files.secret == "" {
				files.secret = p
			}
		case isBuildOutput(filepath.Join(worktreePath, p)):
			files.drop = append(files.drop, p)
		default:
			files.save = append(files.save, p)
		}
	}
	return files, nil
}

// rebuiltFolders are filled by package managers and build tools. Keys and
// settings in them are fixtures that come back with the next install.
var rebuiltFolders = []string{
	"node_modules", "vendor", ".venv", "venv", "site-packages", "__pycache__", "target",
	".cache", ".pytest_cache", ".mypy_cache", ".ruff_cache", ".next", "bin", "dist", "build",
	"coverage",
}

// rebuiltFolder returns the outermost rebuilt folder that holds path, with a
// trailing slash, or "".
func rebuiltFolder(path string) string {
	parts := strings.Split(filepath.ToSlash(path), "/")
	for i, folder := range parts[:len(parts)-1] {
		if slices.Contains(rebuiltFolders, folder) {
			return strings.Join(parts[:i+1], "/") + "/"
		}
	}
	return ""
}

func mayHoldSecrets(path string) bool {
	base := filepath.Base(path)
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

// uncommittedFiles lists changed, staged and untracked files, one by one even
// where a whole folder is new. A file can be staged and yet read the same on
// disk as in HEAD, so the index is compared separately.
func uncommittedFiles(worktreePath string) ([]string, error) {
	changed, err := gitOutput(worktreePath, nil, "diff", "--name-only", "--no-renames", "-z", "HEAD")
	if err != nil {
		return nil, err
	}
	staged, err := stagedFiles(worktreePath)
	if err != nil {
		return nil, err
	}
	untracked, err := gitOutput(worktreePath, nil, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, err
	}
	files := slices.Concat(splitNUL(changed), staged, splitNUL(untracked))
	slices.Sort(files)
	return slices.Compact(files), nil
}

func stagedFiles(worktreePath string) ([]string, error) {
	out, err := gitOutput(worktreePath, nil, "diff", "--cached", "--name-only", "--no-renames", "-z", "HEAD")
	return splitNUL(out), err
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
	return gitWithInput(dir, env, nil, args...)
}

func gitWithInput(dir string, env []string, input io.Reader, args ...string) ([]byte, error) {
	// Optional locks would rewrite the index of a worktree this only reads.
	cmd := gitCommand(context.Background(), dir, append([]string{"--no-optional-locks"}, args...)...)
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdin = input
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s in %s: %w: %s", args[0], dir, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
