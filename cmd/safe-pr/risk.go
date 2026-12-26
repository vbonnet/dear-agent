package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/internal/mergeloop"
	"github.com/vbonnet/dear-agent/internal/safepr"
)

// changedPathsTimeout bounds the local Git diff that lists a branch's changes.
const changedPathsTimeout = 30 * time.Second

// applyRiskTier records the change's risk tier on the request and refuses to
// open a critical pull request as ready, because only a human marks one ready
// (docs/policies/autonomous-merge.ai.md). A change whose paths cannot be
// listed counts as critical.
func applyRiskTier(ctx context.Context, dir string, req *safepr.Request) error {
	tier, reason := mergeloop.TierCritical, ""
	if paths, err := changedPaths(ctx, dir, req.GhArgs); err != nil {
		reason = "its changed paths could not be listed: " + err.Error()
	} else {
		tier, reason = mergeloop.NewPolicy().TierForPaths(paths)
	}
	req.RiskTier, req.RiskReason = tier, reason
	if tier != mergeloop.TierCritical {
		return nil
	}
	if !requestsDraft(req.GhArgs) {
		return fmt.Errorf("refusing to open this pull request as ready: it is in the critical risk tier (%s), "+
			"and only a human marks a critical change ready and merges it. Add --draft and leave it for them. "+
			"The tiers are defined in docs/policies/autonomous-merge.ai.md", reason)
	}
	if req.Session.PlannedBelowCritical() {
		fmt.Fprintf(os.Stderr, "safe-pr: WARNING: this change is critical, but its Wayfinder session was planned at %s. "+
			"Critical work is planned at L or XL. The pull request will say so.\n", req.Session.RiskLevel)
	}
	return nil
}

// changedPaths lists every path the pull request would change, counting both
// sides of a rename. Tests replace it so they need no remote branch.
var changedPaths = func(ctx context.Context, dir string, ghArgs []string) ([]string, error) {
	head := cmp.Or(flagValue(ghArgs, "--head", "-H"), "HEAD")
	if _, branch, qualified := strings.Cut(head, ":"); qualified {
		head = branch
	}
	ctx, cancel := context.WithTimeout(ctx, changedPathsTimeout)
	defer cancel()
	base := cmp.Or(flagValue(ghArgs, "--base", "-B"), defaultBase(ctx, dir))
	// #nosec G204 -- fixed git binary and subcommand; the refs come after --end-of-options.
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "diff", "--name-only", "--no-renames", "-z",
		"--end-of-options", "origin/"+base+"..."+head, "--")
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			err = errors.New(strings.TrimSpace(string(exitErr.Stderr)))
		}
		return nil, fmt.Errorf("git diff origin/%s...%s: %w", base, head, err)
	}
	return strings.FieldsFunc(string(out), func(r rune) bool { return r == 0 }), nil
}

// defaultBase names the branch a pull request targets when no --base is given:
// the remote's default branch, or main when the clone doesn't record one.
func defaultBase(ctx context.Context, dir string) string {
	// #nosec G204 -- fixed git binary and arguments.
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD").Output()
	if branch, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "refs/remotes/origin/"); err == nil && ok {
		return branch
	}
	return "main"
}

// flagValue returns the last value given for a pass-through GitHub CLI flag, in
// its split or inline form, skipping values that belong to other flags.
func flagValue(args []string, long, short string) string {
	value := ""
	for i := 0; i < len(args); i++ {
		if inline, ok := strings.CutPrefix(args[i], long+"="); ok {
			value = inline
			continue
		}
		if !ghCreateFlagConsumesNext(args[i]) || i+1 >= len(args) {
			continue
		}
		if args[i] == long || args[i] == short {
			value = args[i+1]
		}
		i++
	}
	return value
}
