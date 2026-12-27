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
		found := registeredWorktrees(where, repository)
		if len(found) == 1 && found[0].Path == repository && found[0].LookupError != "" {
			return nil, fmt.Errorf("list the worktrees of %s: %s", repository, found[0].LookupError)
		}
		return found, nil
	}
	var out []DiscoveredWorktree
	seen := map[string]bool{}
	for _, folder := range slices.Concat(where.Folders, where.OwnChildren, where.Repositories) {
		probes, err := worktreeProbes(folder)
		if err != nil {
			return nil, err
		}
		for _, probe := range probes {
			// One listing covers the whole repository.
			if seen[canonicalPath(probe)] {
				continue
			}
			for _, dw := range registeredWorktrees(where, probe) {
				if !seen[dw.Path] {
					seen[dw.Path] = true
					out = append(out, dw)
				}
			}
		}
	}
	return out, nil
}

// registeredWorktrees returns the linked worktrees of the repository that probe
// belongs to.
func registeredWorktrees(where agent.WorktreeLocations, probe string) []DiscoveredWorktree {
	wts, err := gitpkg.ListWorktrees(probe)
	if err == nil && len(wts) == 0 {
		err = errors.New("git lists no worktree, not even the main checkout")
	}
	if err != nil {
		return []DiscoveredWorktree{{Path: probe, Repo: filepath.Base(probe), LookupError: err.Error()}}
	}
	mainCheckout := wts[0].Path
	var out []DiscoveredWorktree
	for _, wt := range wts {
		if wt.IsMain {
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
		if _, err := os.Stat(wt.Path); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			dw.LookupError = err.Error()
		}
		out = append(out, dw)
	}
	return out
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

// worktreeProbes returns folders to ask git about: each worktree or clone
// directly in folder, and those one level down in folders that are neither. It
// does not look inside a checkout, whose subfolders would all give the same
// answer.
//
// A missing folder has nothing to sweep and is not an error. An unreadable one
// further down is a probe itself, so that the failure to look is reported.
func worktreeProbes(folder string) ([]string, error) {
	entries, err := os.ReadDir(folder)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("look for worktrees: %w", err)
	}
	var probes []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(folder, entry.Name())
		kind, err := checkoutKind(path)
		if err != nil {
			return nil, err
		}
		if kind != notACheckout {
			probes = append(probes, path)
			continue
		}
		children, err := os.ReadDir(path)
		if err != nil {
			probes = append(probes, path)
			continue
		}
		for _, child := range children {
			if !child.IsDir() {
				continue
			}
			childPath := filepath.Join(path, child.Name())
			kind, err := checkoutKind(childPath)
			if err != nil {
				return nil, err
			}
			// A hidden standalone clone is a tool's scratch copy, not a
			// repository that sessions made worktrees of.
			hiddenClone := kind == mainClone && strings.HasPrefix(child.Name(), ".")
			if kind != notACheckout && !hiddenClone {
				probes = append(probes, childPath)
			}
		}
	}
	return probes, nil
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
