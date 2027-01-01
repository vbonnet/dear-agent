// Command safe-rebase rebases a feature branch onto the latest base branch
// with safety checks: refuses to operate on protected branches, aborts cleanly
// on conflicts, and optionally force-pushes + runs preflight in --auto mode.
//
// Usage:
//
//	safe-rebase [-C <repo-dir>] [--base <branch>] [--auto] [--dry-run]
//	safe-rebase --pr <number> --repo <owner/repo> [--dry-run]
//
// Examples:
//
//	safe-rebase                          # rebase current branch onto main
//	safe-rebase --base develop           # rebase onto develop
//	safe-rebase --auto                   # rebase + force-push + preflight
//	safe-rebase -C ~/worktrees/foo/bar   # operate on a specific worktree
//	safe-rebase --pr 42 --repo o/r       # rebase PR #42 on GitHub, head-guarded
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/vbonnet/dear-agent/internal/safegit"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "\nsafe-rebase: %v\n", err)
		os.Exit(1)
	}
}

// rebaseArgs is either a local worktree rebase or, with --pr, a server-side
// rebase of one pull request.
type rebaseArgs struct {
	local safegit.RebaseConfig
	pr    int
	repo  string
	// localOnly records a flag that only makes sense for a local rebase.
	localOnly string
}

func (a *rebaseArgs) prMode() bool { return a.pr != 0 || a.repo != "" }

// flagNeeds is the error each value-taking flag reports when its value is
// missing, kept word for word from the original parser.
var flagNeeds = map[string]string{
	"-C":        "-C requires a repository directory argument",
	"--base":    "--base requires a branch name argument",
	"--timeout": "--timeout requires a duration argument (e.g. 30s)",
	"--pr":      "--pr requires a pull request number",
	"--repo":    "--repo requires OWNER/REPO",
}

func parseRebaseArgs(argv []string) (*rebaseArgs, bool, error) {
	args := rebaseArgs{}
	for rest := argv; len(rest) > 0; {
		flag := rest[0]
		rest = rest[1:]
		if flag == "-h" || flag == "--help" {
			fmt.Print(usage)
			return nil, true, nil
		}
		var value string
		if need, takesValue := flagNeeds[flag]; takesValue {
			if len(rest) == 0 {
				return nil, false, errors.New(need)
			}
			value, rest = rest[0], rest[1:]
		}
		if err := args.apply(flag, value); err != nil {
			return nil, false, err
		}
	}
	if err := args.validate(); err != nil {
		return nil, false, err
	}
	return &args, false, nil
}

// apply records one flag and its value (empty for boolean flags).
func (a *rebaseArgs) apply(flag, value string) error {
	cfg := &a.local
	switch flag {
	case "-C":
		cfg.RepoDir = value
		a.localOnly = flag
	case "--base":
		cfg.BaseBranch = value
		a.localOnly = flag
	case "--auto":
		cfg.Auto = true
		a.localOnly = flag
	case "--dry-run":
		cfg.DryRun = true
	case "--timeout":
		d, err := time.ParseDuration(value)
		if err != nil {
			return fmt.Errorf("invalid --timeout %q: %w", value, err)
		}
		cfg.Timeout = d
	case "--pr":
		n, err := strconv.Atoi(value)
		if err != nil || n <= 0 {
			return fmt.Errorf("invalid --pr %q: want a positive number", value)
		}
		a.pr = n
	case "--repo":
		a.repo = value
	default:
		return fmt.Errorf("unknown flag %q — see safe-rebase --help", flag)
	}
	return nil
}

// validate rejects flag combinations PR mode cannot honour (SAFE-REBASE-08).
func (a *rebaseArgs) validate() error {
	if !a.prMode() {
		return nil
	}
	if a.pr == 0 || a.repo == "" {
		return errors.New("--pr and --repo must be given together")
	}
	if a.localOnly != "" {
		return fmt.Errorf("%s does not apply with --pr: the PR is rebased on GitHub onto its own base", a.localOnly)
	}
	return nil
}

func run(argv []string) error {
	args, help, err := parseRebaseArgs(argv)
	if err != nil {
		return err
	}
	if help {
		return nil
	}

	if args.prMode() {
		res, err := safegit.SafeRebasePR(context.Background(), safegit.PRRebaseConfig{
			Repo: args.repo, PR: args.pr, DryRun: args.local.DryRun, Timeout: args.local.Timeout,
		}, nil)
		if err != nil {
			return err
		}
		if os.Getenv("SAFE_REBASE_PRINT_HEAD") == "1" && res.ResultHead != "" {
			fmt.Println(res.ResultHead)
		}
		switch {
		case res.AlreadyCurrent:
			fmt.Fprintf(os.Stderr, "\nsafe-rebase: nothing to do — PR #%d (%s) already holds the newest %s\n", args.pr, res.HeadRef, res.BaseRef)
		case res.Updated && safegit.RESTOnlySession():
			fmt.Fprintf(os.Stderr, "\nsafe-rebase: done — %s merged into PR #%d (%s) on GitHub, since a cloud session cannot rebase it there\n", res.BaseRef, args.pr, res.HeadRef)
		case res.Updated:
			fmt.Fprintf(os.Stderr, "\nsafe-rebase: done — PR #%d (%s) rebased onto %s on GitHub\n", args.pr, res.HeadRef, res.BaseRef)
		}
		return nil
	}

	result, err := safegit.SafeRebase(args.local)
	if err != nil {
		if result != nil && len(result.Conflicts) > 0 {
			fmt.Fprintf(os.Stderr, "\nConflicting files:\n")
			for _, f := range result.Conflicts {
				fmt.Fprintf(os.Stderr, "  %s\n", f)
			}
		}
		return err
	}

	fmt.Fprintf(os.Stderr, "\nsafe-rebase: done — %s rebased onto %s (%d commit(s))\n",
		result.Branch, result.BaseBranch, result.CommitsAfter)
	if result.Pushed {
		fmt.Fprintln(os.Stderr, "safe-rebase: branch force-pushed to origin")
	}
	if result.Preflight {
		fmt.Fprintln(os.Stderr, "safe-rebase: preflight passed")
	}
	return nil
}

const usage = `safe-rebase — rebase a feature branch onto main with safety checks.

Leave unchanged drafts alone until both reviews are clean, there is a
conflict or the author needs a newer base (AGENTS.md).
Force-push is legitimate ONLY on feature branches during rebase — this wrapper
enforces that invariant by refusing to operate on protected branches.

Usage:
  safe-rebase [-C <repo-dir>] [--base <branch>] [--auto] [--dry-run]
  safe-rebase --pr <number> --repo <owner/repo> [--dry-run] [--timeout <dur>]

Flags:
  -C <repo-dir>     operate on this repository / worktree
  --base <branch>   branch to rebase onto (default: main)
  --auto            after clean rebase: force-push + run make preflight
  --pr <number>     rebase this pull request on GitHub (needs --repo)
  --repo <o/r>      repository of --pr
  --dry-run         report what would happen without doing it
  --timeout <dur>   timeout for network ops (default 30s)
  -h, --help        show this help

Behavior:
  1. Fetches origin/<base> to get the latest state
  2. Runs git rebase origin/<base> on the current branch
  3. On conflict: aborts the rebase, reports conflicting files, exits non-zero
  4. On clean rebase: reports success
  5. With --auto: force-pushes (--force-with-lease) + runs make preflight

PR mode (--pr):
  GitHub rebases the PR head onto its base with the head SHA read first as
  the expected head, so a push that lands in between is refused. Closed PRs,
  fork heads and protected head branches are refused. Conflicts are refused
  by GitHub and reported, never resolved. No local checkout is touched.
  A Claude Code cloud session cannot ask for a rebase, so GitHub merges the
  base into the PR head there, with the same checks and the same expected head.

Safety:
  - REFUSES to operate on protected branches (main, master, develop, release)
  - Uses --force-with-lease (not --force) to protect against upstream changes
  - Network ops bounded by timeout + GIT_TERMINAL_PROMPT=0
  - Conflicts are NEVER auto-resolved — agents must report them for human review

Audit log:
  Every operation is logged to ~/.local/state/dear-agent/safe-rebase-audit.jsonl
  (override with SAFE_MERGE_AUDIT_DIR).
`
