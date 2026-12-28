// install-post-merge-hook installs the post-merge trigger into the hooks
// directory git actually consults — honouring core.hooksPath, and refusing to
// clobber a chezmoi-managed hooks dir. The hook rebuilds the managed AGM,
// AGM reaper, VROOM dispatch, and Wayfinder binaries whose source changed
// (Stage 1) and reaps provably-merged worktrees (Stage 2) after a PR lands on
// the default branch.
//
// Why this is its own tool (not `agm admin install-hooks`): install-hooks
// manages Claude Code hooks under ~/.claude/hooks. This is a *git* hook, and on
// this host git's effective hooks dir is core.hooksPath (a repo-local
// .git/hooks would be silently bypassed). Getting that resolution right is the
// whole job — install to the wrong dir and the trigger never fires.
//
// It is a Go binary rather than a shell script on purpose: per
// AGENTS.md principle 4 ("Go is the default") and the language-policy
// CI gate, non-trivial install logic belongs in Go where it is testable.
//
// Positive-guidance stance (principle 2): when it cannot safely complete an
// install, it explains what it found and the exact right way to finish, rather
// than failing blindly or overwriting your work.
//
// With --refresh it only updates: a copy that is exactly a version this
// repository shipped is replaced with the current one, and everything else stays
// as it is. `make dear-deploy-sync` runs it that way, and the hook itself runs
// that target after a merge, so a merged fix to the hook reaches the host.
//
// Exit codes: 0 installed/up-to-date, 1 conflict or error, 3 chezmoi-managed.
// With --refresh a hook that is left alone is not a failure.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/vbonnet/dear-agent/internal/deploy"
)

var hookPath = filepath.Join("scripts", "git-hooks", "post-merge")

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr *os.File) int {
	flags := flag.NewFlagSet("install-post-merge-hook", flag.ContinueOnError)
	flags.SetOutput(stderr)
	refresh := flags.Bool("refresh", false, "only update a copy that this repository shipped")
	if err := flags.Parse(args); err != nil {
		return 1
	}
	repoRoot, err := gitOutput("rev-parse", "--show-toplevel")
	if err != nil {
		fmt.Fprintf(stderr, "Error: not in a git repository: %v\n", err)
		return 1
	}
	hookSrc := filepath.Join(repoRoot, hookPath)
	srcBytes, err := os.ReadFile(hookSrc)
	if err != nil {
		fmt.Fprintf(stderr, "Error: hook source not found at %s: %v\n", hookSrc, err)
		return 1
	}

	home, _ := os.UserHomeDir()
	hooksDir, sourceNote := resolveHooksDir(repoRoot, home)
	hookDst := filepath.Join(hooksDir, "post-merge")
	fmt.Fprintf(stdout, "Target: %s\n        (%s)\n\n", hookDst, sourceNote)
	if *refresh {
		if reason := whyNotRefreshable(); reason != "" {
			fmt.Fprintln(stdout, reason)
			return 0
		}
	}

	existing, installed, err := installedHook(hookDst)
	if err != nil {
		fmt.Fprintf(stderr, "Error: cannot inspect %s: %v\n", hookDst, err)
		return 1
	}
	if !installed && *refresh {
		fmt.Fprintln(stdout, "No post-merge hook is installed — nothing to refresh.")
		return 0
	}
	if existing != nil && bytes.Equal(existing, srcBytes) {
		fmt.Fprintln(stdout, "Already installed and up to date — nothing to do.")
		return 0
	}
	if code := refuse(stderr, installed, existing, hookSrc, hookDst, home); code != 0 {
		if *refresh {
			return 0
		}
		return code
	}
	return install(repoRoot, hookDst, stdout, stderr)
}

// installedHook only reads regular files. A link, even one whose target is
// absent, occupies the path and must never be mistaken for a first install.
func installedHook(path string) (content []byte, installed bool, err error) {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case !info.Mode().IsRegular():
		return nil, true, nil
	default:
		content, err = os.ReadFile(path)
		return content, true, err
	}
}

// whyNotRefreshable explains when deploy cannot identify the original checkout.
func whyNotRefreshable() string {
	if relative := relativeHooksPath(); relative != "" {
		return "core.hooksPath = " + relative + " is a folder in each checkout, so a deploy cannot tell which one to refresh.\n" +
			"Run `make install-post-merge-hook` in the checkout that uses the hook."
	}
	return ""
}

// refuse explains why the hook cannot be written, returning zero only when
// the path is free or the existing copy is ours to update.
func refuse(stderr *os.File, installed bool, existing []byte, hookSrc, hookDst, home string) int {
	managed, known := chezmoiManaged()
	if !known {
		fmt.Fprintln(stderr, "Cannot determine what chezmoi manages. Leaving the hook path unchanged.")
		return 1
	}
	if existing != nil && !chezmoiLists(managed, hookDst, home) && isShippedCopy(hookDst, existing) {
		return 0
	}
	hooksDir := filepath.Dir(hookDst)
	if isChezmoiManaged(managed, hooksDir, home) {
		fmt.Fprint(stderr, chezmoiGuidance(hooksDir, hookSrc, hookDst))
		return 3
	}
	if installed {
		fmt.Fprint(stderr, conflictGuidance(hookDst, hookSrc))
		return 1
	}
	return 0
}

// isShippedCopy reports whether the installed hook is a plain file with exactly
// the content of a version in this repository's history. Such a copy holds
// nothing of the user's own, so replacing it loses nothing.
func isShippedCopy(path string, content []byte) bool {
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return false
	}
	hash := gitCommand("hash-object", "--no-filters", "--stdin")
	hash.Stdin = bytes.NewReader(content)
	id, err := hash.Output()
	if err != nil {
		return false
	}
	// Each line reads ":<old mode> <mode> <old id> <id> <status>\t<path>".
	history, err := gitOutput("log", "--format=", "--raw", "--no-abbrev", "--no-renames", "HEAD", "--", ":/"+filepath.ToSlash(hookPath))
	if err != nil {
		return false
	}
	return slices.Contains(strings.Fields(history), strings.TrimSpace(string(id)))
}

// install writes the hook through deploy's atomic replace, so that a hook which
// is running at that moment keeps the file it started with.
func install(repoRoot, hookDst string, stdout, stderr *os.File) int {
	result, err := deploy.Deploy(
		deploy.Artifact{Name: "post-merge-hook", Source: hookPath, Deployed: hookDst, Mode: "0755"},
		deploy.Options{RepoRoot: repoRoot},
	)
	if err != nil {
		fmt.Fprintf(stderr, "Error: cannot install the hook: %v\n", err)
		return 1
	}
	if result.Action == deploy.ActionUpdated {
		fmt.Fprintf(stdout, "✓ Updated: %s\n", hookDst)
		return 0
	}
	fmt.Fprintf(stdout, "✓ Installed: %s (default-branch merges only)\n", hookDst)
	fmt.Fprintln(stdout, "    Stage 1: rebuild Go binaries whose source changed (agm, agm-reaper, vroom-dispatch, wayfinder)")
	fmt.Fprintln(stdout, "    Stage 2: agm worktree sweep --execute (reap provably-merged worktrees)")
	fmt.Fprintln(stdout, "    Stage 3: bd close beads cited by Closes/Fixes/Resolves in the merge")
	fmt.Fprintln(stdout, "")
	fmt.Fprintln(stdout, "It runs after `git pull`/`git merge` lands a PR on the default branch.")
	fmt.Fprintln(stdout, "Disable per-shell with: export DEAR_AGENT_POST_MERGE_REBUILD=0 (Stage 1)")
	fmt.Fprintln(stdout, "                        export AGM_POST_MERGE_SWEEP=0           (Stage 2)")
	fmt.Fprintln(stdout, "                        export DEAR_AGENT_POST_MERGE_BEAD_TRANSITION=0 (Stage 3)")
	return 0
}

// resolveHooksDir returns the dir git will actually use for hooks (mirroring
// git's own precedence: core.hooksPath wins over .git/hooks) plus a short note
// describing where it came from.
func resolveHooksDir(repoRoot, home string) (dir, note string) {
	if cp, err := gitOutput("config", "--get", "core.hooksPath"); err == nil && cp != "" {
		return expandHooksPath(cp, repoRoot, home), "core.hooksPath = " + expandHooksPath(cp, repoRoot, home)
	}
	gitPath, err := gitOutput("rev-parse", "--git-path", "hooks")
	if err != nil || gitPath == "" {
		gitPath = filepath.Join(".git", "hooks")
	}
	if !filepath.IsAbs(gitPath) {
		gitPath = filepath.Join(repoRoot, gitPath)
	}
	return gitPath, "repo-local hooks dir = " + gitPath
}

// relativeHooksPath returns core.hooksPath if git resolves it against the
// checkout that a hook runs in, and nothing otherwise.
func relativeHooksPath() string {
	path, err := gitOutput("config", "--get", "core.hooksPath")
	if err != nil || strings.HasPrefix(path, "~/") || filepath.IsAbs(path) {
		return ""
	}
	return path
}

// expandHooksPath interprets a core.hooksPath value exactly as git does: a
// leading ~ expands to home, and a relative path resolves against the repo
// root.
func expandHooksPath(raw, repoRoot, home string) string {
	switch {
	case strings.HasPrefix(raw, "~/"):
		return filepath.Join(home, raw[2:])
	case filepath.IsAbs(raw):
		return raw
	default:
		return filepath.Join(repoRoot, raw)
	}
}

// isChezmoiManaged reports whether hooksDir (or a post-merge under it) appears
// in `chezmoi managed` output (paths there are relative to home).
func isChezmoiManaged(managedOutput, hooksDir, home string) bool {
	return chezmoiLists(managedOutput, hooksDir, home) ||
		chezmoiLists(managedOutput, filepath.Join(hooksDir, "post-merge"), home)
}

// chezmoiLists reports whether path itself is in `chezmoi managed` output. For a
// folder that says nothing about the files in it: chezmoi leaves those it does
// not list as they are.
func chezmoiLists(managedOutput, path, home string) bool {
	rel, err := filepath.Rel(home, path)
	if err != nil {
		return false
	}
	for line := range strings.Lines(managedOutput) {
		if strings.TrimSpace(line) == rel {
			return true
		}
	}
	return false
}

func chezmoiGuidance(hooksDir, hookSrc, hookDst string) string {
	return fmt.Sprintf(`The effective hooks dir is managed by chezmoi:
  %s

Not writing there directly — chezmoi would revert it on the next apply.
Finish the install through chezmoi so the hook is versioned in your dotfiles:

  cp %q "$(chezmoi source-path %q)/post-merge"
  chezmoi apply %q
  chmod +x %q

(The canonical, reviewed copy lives in this repo at
 scripts/git-hooks/post-merge — keep the chezmoi copy in sync with it.)
`, hooksDir, hookSrc, hooksDir, hookDst, hookDst)
}

func conflictGuidance(hookDst, hookSrc string) string {
	return fmt.Sprintf(`A different post-merge hook already exists at:
  %s

Not overwriting it. To adopt this one, review the existing hook then either:
  • merge its logic with %s, or
  • remove the existing hook and re-run this installer.

Tip: this repo's hook runs `+"`agm worktree sweep --execute`"+` only on the
default branch and exits 0 unconditionally, so it composes cleanly if you
append it to an existing post-merge hook.
`, hookDst, hookSrc)
}

// gitCommand runs git for the repository of the current folder. A git hook
// passes on variables that name the repository it runs for.
func gitCommand(args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(variable string) bool {
		name, _, _ := strings.Cut(variable, "=")
		return slices.Contains([]string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_PREFIX"}, name)
	})
	return cmd
}

// gitOutput runs a git command and returns trimmed stdout.
func gitOutput(args ...string) (string, error) {
	out, err := gitCommand(args...).Output()
	return strings.TrimSpace(string(out)), err
}

// chezmoiManaged returns the output of `chezmoi managed`, which is empty on a
// host without chezmoi. known is false when chezmoi is there and cannot tell.
func chezmoiManaged() (output string, known bool) {
	if _, err := exec.LookPath("chezmoi"); err != nil {
		return "", true
	}
	out, err := exec.Command("chezmoi", "managed").Output()
	return string(out), err == nil
}
