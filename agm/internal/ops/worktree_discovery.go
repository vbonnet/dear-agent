package ops

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/vbonnet/dear-agent/agm/internal/agent"
	gitpkg "github.com/vbonnet/dear-agent/agm/internal/git"
)

// outsideSweptFolders is the reason given for a worktree that a swept
// repository has registered somewhere the sweep does not clean.
const outsideSweptFolders = "outside-swept-folders"

// Discover returns the linked worktrees of every repository that is in one of
// the given locations or has a worktree there. Main checkouts are left out, and
// so are registrations whose folder is gone, which `git worktree prune` handles.
//
// Git lists a repository's worktrees wherever they are. One outside the given
// locations is returned with Outside set, so that a place nobody cleans shows
// up in the report instead of filling the disk unseen. The same goes for a path
// that cannot be read, which is returned with its LookupError.
//
// With a repository it returns that one's worktrees only, and asks the
// repository itself, wherever it is. One that cannot be listed is an error,
// because the caller named it.
func (RealSweepDeps) Discover(where agent.WorktreeLocations, repository string) ([]DiscoveredWorktree, error) {
	where = resolveLocations(where)
	if repository != "" {
		wts, err := worktreeProbe{path: repository}.worktrees()
		if err != nil {
			return nil, fmt.Errorf("list the worktrees of %s: %w", repository, err)
		}
		return registeredWorktrees(where, wts), nil
	}
	var out, failures []DiscoveredWorktree
	seen := map[string]int{}
	for _, folder := range slices.Concat(where.Folders, where.OwnChildren, where.Repositories) {
		for _, probe := range worktreeProbes(folder) {
			// One listing covers the whole repository.
			if _, ok := seen[canonicalPath(probe.path)]; ok {
				continue
			}
			wts, err := probe.worktrees()
			if err != nil {
				failures = append(failures, DiscoveredWorktree{
					Path: probe.path, Repo: repoLabel(where, probe.path, probe.path), LookupError: err.Error(),
				})
				continue
			}
			for _, dw := range registeredWorktrees(where, wts) {
				if _, ok := seen[dw.Path]; !ok {
					seen[dw.Path] = len(out)
					out = append(out, dw)
				}
			}
		}
	}
	// A failed probe knows only its path. A healthy sibling may still supply
	// the registration, including its owner, lock and location.
	for _, failure := range failures {
		path := canonicalPath(failure.Path)
		if i, ok := seen[path]; ok {
			if out[i].LookupError == "" {
				out[i].LookupError = failure.LookupError
			}
			continue
		}
		seen[path] = len(out)
		out = append(out, failure)
	}
	return out, nil
}

func registeredWorktrees(where agent.WorktreeLocations, wts []gitpkg.Worktree) []DiscoveredWorktree {
	mainCheckout := wts[0].Path
	var out []DiscoveredWorktree
	for _, wt := range wts {
		if wt.IsMain {
			continue
		}
		if _, err := os.Stat(wt.Path); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		dw := DiscoveredWorktree{
			Path:       wt.Path,
			Repo:       repoLabel(where, wt.Path, mainCheckout),
			Branch:     wt.Branch,
			Locked:     wt.Locked,
			LockReason: wt.LockReason,
			Outside:    !coveredBy(where, wt.Path, mainCheckout),
		}
		if err := checkLinkedWorktree(wt.Path); err != nil {
			dw.LookupError = err.Error()
		}
		out = append(out, dw)
	}
	return out
}

// checkLinkedWorktree returns why path cannot be asked about as a linked worktree.
// Git lists what it registered, without looking whether the folder still is one,
// and commands run in a folder that is not answer for another repository.
func checkLinkedWorktree(path string) error {
	kind, err := checkoutKind(path)
	if err != nil {
		return err
	}
	if kind != linkedWorktree {
		return errors.New("the .git file that makes it a worktree is gone or replaced")
	}
	return gitpkg.CheckWorktreeLink(path)
}

// repoLabel names the repository as its folder in ~/worktrees/<repo>/<name>
// does, and otherwise after its main checkout. The folders of a harness app are
// named after its own chats.
func repoLabel(where agent.WorktreeLocations, worktreePath, mainCheckout string) string {
	for _, folder := range where.Folders {
		if !underBase(worktreePath, folder) {
			continue
		}
		rel, err := filepath.Rel(folder, worktreePath)
		if err != nil {
			continue
		}
		if repo, _, nested := strings.Cut(rel, string(filepath.Separator)); nested {
			return repo
		}
	}
	return filepath.Base(mainCheckout)
}

func coveredBy(where agent.WorktreeLocations, worktreePath, mainCheckout string) bool {
	for _, folder := range where.Folders {
		if underBase(worktreePath, folder) {
			return true
		}
	}
	if slices.Contains(where.OwnChildren, filepath.Dir(worktreePath)) {
		return true
	}
	for _, folder := range where.InRepo {
		if underBase(worktreePath, filepath.Join(mainCheckout, folder)) {
			return true
		}
	}
	return false
}

// worktreeProbe is a folder to ask git about, or one that could not be looked at.
type worktreeProbe struct {
	path string
	err  error
}

func (p worktreeProbe) worktrees() ([]gitpkg.Worktree, error) {
	if p.err != nil {
		// Git may still answer, for a repository further up.
		return nil, p.err
	}
	wts, err := gitpkg.ListWorktrees(p.path)
	if err == nil && len(wts) == 0 {
		err = errors.New("git lists no worktree, not even the main checkout")
	}
	return wts, err
}

// worktreeProbes returns each worktree or clone directly in folder, and those one
// level down in folders that are neither. It does not look inside a checkout,
// whose subfolders would all give the same answer.
//
// A missing folder has nothing to sweep. One that cannot be read is a probe with
// its error, so that it is reported and the folders beside it are still swept.
func worktreeProbes(folder string) []worktreeProbe {
	entries, err := os.ReadDir(folder)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return []worktreeProbe{{path: folder, err: err}}
	}
	var probes []worktreeProbe
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(folder, entry.Name())
		kind, err := checkoutKind(path)
		if err != nil || kind != notACheckout {
			probes = append(probes, worktreeProbe{path, err})
			continue
		}
		children, err := os.ReadDir(path)
		if err != nil {
			probes = append(probes, worktreeProbe{path, err})
			continue
		}
		for _, child := range children {
			if !child.IsDir() {
				continue
			}
			childPath := filepath.Join(path, child.Name())
			kind, err := checkoutKind(childPath)
			// A hidden standalone clone is a tool's scratch copy, not a
			// repository that sessions made worktrees of.
			hiddenClone := kind == mainClone && strings.HasPrefix(child.Name(), ".")
			if err != nil || kind != notACheckout && !hiddenClone {
				probes = append(probes, worktreeProbe{childPath, err})
			}
		}
	}
	return probes
}

type checkout int

const (
	notACheckout checkout = iota
	linkedWorktree
	mainClone
)

func checkoutKind(path string) (checkout, error) {
	gitPath := filepath.Join(path, ".git")
	info, err := os.Stat(gitPath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return notACheckout, nil
	case err != nil:
		return notACheckout, fmt.Errorf("stat %s: %w", gitPath, err)
	case info.IsDir():
		return mainClone, nil
	case !info.Mode().IsRegular():
		return notACheckout, fmt.Errorf("%s is not a regular file", gitPath)
	}
	return linkedWorktree, nil
}

// resolveLocations makes the folders comparable with the paths git reports,
// which have their symlinks resolved (macOS keeps /var under /private).
func resolveLocations(where agent.WorktreeLocations) agent.WorktreeLocations {
	return agent.WorktreeLocations{
		Folders:     canonicalPaths(where.Folders),
		OwnChildren: canonicalPaths(where.OwnChildren),
		InRepo:      where.InRepo,

		Repositories: canonicalPaths(where.Repositories),
	}
}

func canonicalPaths(paths []string) []string {
	var out []string
	for _, p := range paths {
		if c := canonicalPath(p); c != "" && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}
