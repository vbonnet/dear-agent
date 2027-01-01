// Command safe-merge is the authorised, vetted path for merging GitHub PRs.
//
// It enforces AGENTS.md principle 9: an atomic wrapper that cannot be bypassed.
// Raw `gh pr merge` is denied by a PreToolUse hook that redirects here.
//
// Gates (all must pass before merge executes):
//  1. All provider-required CI checks pass — no reds, no pending.
//  2. No unresolved review threads (security-* threads need a written verdict).
//  3. Head commit is ≥ 5 minutes old (soak time).
//
// After a successful merge: local worktree and branch are cleaned up.
//
// Usage:
//
//	safe-merge --pr <number> [--repo owner/repo] [--watch] [--watch-timeout 45m] [--dry-run]
//
// Examples:
//
//	safe-merge --pr 42
//	safe-merge --pr 42 --repo vbonnet/dear-agent
//	safe-merge --pr 42 --watch
//	safe-merge --pr 42 --dry-run
//	safe-merge --pr 45 --stack
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/vbonnet/dear-agent/internal/safegit"
	"github.com/vbonnet/dear-agent/pkg/otelsetup"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "\nsafe-merge: %v\n", err)
		os.Exit(1)
	}
}

func run(argv []string) error {
	// Subcommand dispatch: `safe-merge break-glass <pr>` is the audited,
	// TTY-only escape hatch (docs §4.4/§5 P5). It is deliberately NOT a flag on
	// the normal merge path — break-glass bypasses every gate and must be
	// impossible to trigger accidentally or from an agent.
	if len(argv) > 0 && argv[0] == "break-glass" {
		return runBreakGlass(argv[1:])
	}

	fs := flag.NewFlagSet("safe-merge", flag.ContinueOnError)
	fs.Usage = func() { fmt.Print(usage) }

	prNum := fs.Int("pr", 0, "pull request number (required)")
	repo := fs.String("repo", "", "GitHub repo as owner/repo (default: GITHUB_REPOSITORY env var)")
	watch := fs.Bool("watch", false, "poll until all gates pass or timeout elapses")
	watchTimeout := fs.Duration("watch-timeout", safegit.DefaultWatchTimeout, "how long to wait in watch mode")
	dryRun := fs.Bool("dry-run", false, "check gates but do not execute the merge")
	configPath := fs.String("config", "", "path to .safe-merge.yml (default: repo root; absent → P4 gates skipped)")
	stack := fs.Bool("stack", false, "also check and merge the open pull requests below this one in its stack")
	skipReviewCheck := fs.Bool("skip-review-check", false, "bypass unresolved-thread gate (audited; emergency use only)")

	if err := fs.Parse(argv); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	if *prNum == 0 {
		fs.Usage()
		return fmt.Errorf("--pr is required")
	}

	resolvedRepo := *repo
	if resolvedRepo == "" {
		resolvedRepo = os.Getenv("GITHUB_REPOSITORY")
	}
	if resolvedRepo == "" {
		return fmt.Errorf("--repo or GITHUB_REPOSITORY must be set")
	}

	// Tracing is opt-in: a no-op unless OTEL_EXPORTER_OTLP_ENDPOINT is set
	// (run `otel-local up` and `eval "$(otel-local env)"` to collect spans).
	shutdown := otelsetup.InitTracer("safe-merge")
	defer func() {
		if err := shutdown(context.Background()); err != nil {
			fmt.Fprintf(os.Stderr, "safe-merge: otel shutdown: %v\n", err)
		}
	}()

	return safeMerge(context.Background(), safegit.MergeConfig{
		PRNumber:        *prNum,
		Repo:            resolvedRepo,
		DryRun:          *dryRun,
		Watch:           *watch,
		WatchTimeout:    *watchTimeout,
		ConfigPath:      *configPath,
		SkipReviewCheck: *skipReviewCheck,
		Stack:           *stack,
	})
}

// safeMerge is a variable so that tests can read the request built from flags.
var safeMerge = safegit.SafeMergeContext

const usage = `safe-merge — vetted, gated PR merger (AGENTS.md principle 9 wrapper).

Raw 'gh pr merge' is denied; use this instead.

Usage:
  safe-merge --pr <number> [--repo owner/repo] [flags]

Flags:
  --pr <number>            pull request number to merge (required)
  --repo owner/repo        GitHub repo (default: GITHUB_REPOSITORY env var)
  --watch                  poll until all gates pass (default: one-shot)
  --watch-timeout <dur>    how long to wait in watch mode (default: 45m)
  --dry-run                check gates only; do not execute merge
  --stack                  also merge the open pull requests below this one in
                           its stack, after every gate has passed on each
  --config <path>          path to .safe-merge.yml (default: repo root)
  --skip-review-check      bypass unresolved-thread gate (audited; emergency use only)
  -h, --help               show this help

Gates enforced before merging:
  1. Required CI checks pass (no failures, no pending)
  2. No unresolved review threads
  3. Head commit ≥ 5 minutes old (soak time)
  4. Head contains the independently resolved live base tip. A stale branch is
     offered to the provider's anchored update operation only when its merge
     state is explicitly safe. The accepted request blocks this attempt; a
     later attempt must observe the updated head and re-run every gate. This
     runs last, so a CI cycle is only spent on a PR that already cleared every
     other gate. A conflicting branch is never rewritten.

P4 gates (only when a .safe-merge.yml is present — see below):
  - expected_reviewers: each listed reviewer must have a review newer than the
    head SHA push. A reviewer that posts a review only when it has findings,
    such as Codex, also passes when its status comment shows a finished review
    of the head commit. A review that never arrives, or one that predates the
    last push (stale), is surfaced — never a silent pass.
  - required_personas: safe-merge asks each listed persona to review the diff
    and blocks on anything it says must be fixed first. Which model answers
    doesn't matter; the persona registry (pkg/reviewpersona) decides who may
    block. A review that can't run or breaks also blocks. The same diff is
    reviewed once.
  - flaky_checks: a failing flaky check gets one sanctioned rerun
    (gh run rerun --failed); a second failure is a real block.

.safe-merge.yml (repo root or --config):
  expected_reviewers:
    - login: "some-reviewer[bot]"
      timeout_minutes: 30
      require_newer_than_push: true
  required_personas: [security-engineer, qa-engineer]
  flaky_checks:
    - name: "TestFullLifecycle"
      max_retries: 1
  # Auto-approve decision taxonomy (bead ce-onj5): AUTO-APPROVE by default,
  # HUMAN only for the named high-stakes categories. Shared with the VROOM
  # escalation classifier; omitting it falls back to the built-in default.
  approval_policy:
    auto_approve_default: true
    human_required:
      - name: security-boundary
        reason: "touches a security boundary"
        patterns: ['(?i)\bwrite.?guard\b']

Stacks:
  GitHub merges a stack from the bottom, so merging one pull request of it also
  merges every open one below. Without --stack, safe-merge refuses a pull
  request that has any. With it, each of them must pass the same gates, and the
  merge is one request that lands them all, one squash commit each. main then
  moves once, so a stack waits for one round of checks instead of one per pull
  request. A stack that is behind its base is reported, never updated: it has to
  stay linear, so rebase it.

Watch mode:
  With --watch, safe-merge polls every 30 seconds until all gates pass or
  --watch-timeout expires. Useful when CI is still running. Flake-valve retry
  counts persist across watch attempts so a check is never rerun beyond
  max_retries.

Audit log:
  Every attempt is logged to ~/.local/state/dear-agent/safe-merge-audit.jsonl
  (override with SAFE_MERGE_AUDIT_DIR).

Merge execution uses GitHub auto-merge so protected direct-merge policies and
merge queues remain supported. A pull request in a stack merges through the
asynchronous REST merge instead, because the provider refuses the auto-merge
mutation for those. Either way the exact head SHA is pinned, and diagnostics
name the interface that was actually used. A Claude Code cloud session refuses
'gh pr' and GraphQL, so there every gate reads GitHub's REST API, one more gate
asks GitHub whether it would merge, and the merge is a REST squash merge.

Post-merge: the local worktree is removed and local branch deletion is attempted
on a best-effort basis; a squash merge leaves the gated head off the local base,
so git refuses to delete a topic branch it cannot see as merged and the branch
stays. The ordinary route asks GitHub to delete the remote branch
(gh pr merge --delete-branch).
The stacked route cannot, and does not delete it itself; instead it reads the
head ref in the repository that holds it and says so if the branch survives,
whatever the repository's auto-deletion setting claims.
`

// WatchInterval is re-exported to allow overriding in tests.
var _ = time.Second
