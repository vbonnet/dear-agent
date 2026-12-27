package agent

import (
	"os"
	"path/filepath"
)

// WorktreeLocations says where git worktrees made by a harness end up.
type WorktreeLocations struct {
	// Folders hold <repo>/<name> or <name> worktrees that sessions make there
	// themselves.
	Folders []string
	// OwnChildren are folders in which only a worktree directly inside is made
	// by a session. The harness app keeps its own worktrees one level deeper
	// and removes those itself, by rules only it knows, such as keeping the
	// ones of pinned chats.
	OwnChildren []string
	// InRepo are folders relative to a repository's main checkout.
	InRepo []string
	// Repositories are folders that hold main checkouts. Nothing in them is
	// cleaned. They are how a repository is found whose only worktrees are in
	// its own InRepo folders.
	Repositories []string
}

// harnessWorktreeLocations has one entry for every harness, empty ones
// included, and a test holds it to that. Cleanup reads it, so a harness that is
// missing here leaks every worktree its sessions make.
var harnessWorktreeLocations = map[string]func(home string) WorktreeLocations{
	// `claude --worktree`, subagents and the desktop app.
	"claude-code": inRepo(filepath.Join(".claude", "worktrees")),
	// The Codex app makes $CODEX_HOME/worktrees/<id>/<repo> and prunes those.
	// Its sessions also run `git worktree add` into the same folder.
	"codex-cli": func(home string) WorktreeLocations {
		codexHome := os.Getenv("CODEX_HOME")
		if codexHome == "" {
			codexHome = filepath.Join(home, ".codex")
		}
		return WorktreeLocations{OwnChildren: []string{filepath.Join(codexHome, "worktrees")}}
	},
	// `gemini --worktree`, which leaves the removal to the user.
	"agy":        inRepo(filepath.Join(".gemini", "worktrees")),
	"gemini-cli": inRepo(filepath.Join(".gemini", "worktrees")),
	// No folder of their own is known. A worktree their sessions make anywhere
	// else is reported by the sweep as outside the folders it cleans.
	"opencode-cli": noWorktrees,
	"pi-cli":       noWorktrees,
}

func inRepo(folder string) func(string) WorktreeLocations {
	return func(string) WorktreeLocations { return WorktreeLocations{InRepo: []string{folder}} }
}

func noWorktrees(string) WorktreeLocations { return WorktreeLocations{} }

// AllWorktreeLocations merges the locations of every known harness with
// ~/worktrees, where the repository's own guidance has sessions put them, and
// ~/src, where it has main checkouts.
func AllWorktreeLocations(home string) WorktreeLocations {
	all := WorktreeLocations{
		Folders:      []string{filepath.Join(home, "worktrees")},
		Repositories: []string{filepath.Join(home, "src")},
	}
	inRepoSeen := map[string]bool{}
	for _, name := range KnownHarnesses() {
		locations, ok := harnessWorktreeLocations[name]
		if !ok {
			continue
		}
		l := locations(home)
		all.Folders = append(all.Folders, l.Folders...)
		all.OwnChildren = append(all.OwnChildren, l.OwnChildren...)
		all.Repositories = append(all.Repositories, l.Repositories...)
		for _, folder := range l.InRepo {
			if !inRepoSeen[folder] {
				inRepoSeen[folder] = true
				all.InRepo = append(all.InRepo, folder)
			}
		}
	}
	return all
}
