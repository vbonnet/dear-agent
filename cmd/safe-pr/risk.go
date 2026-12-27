package main

import (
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

// changedPaths lists every path the pull request would change, from the root
// of the repository and counting both sides of a rename. Tests replace it so
// they need no remote branch.
var changedPaths = func(ctx context.Context, dir string, ghArgs []string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, changedPathsTimeout)
	defer cancel()
	base, head, err := pullRequestRefs(ctx, dir, ghArgs)
	if err != nil {
		return nil, err
	}
	// The three --no and --ignore options undo user configuration that would
	// hide or shorten paths.
	out, err := gitOutput(ctx, dir, "diff", "--name-only", "--no-renames", "--no-relative", "--ignore-submodules=none",
		"-z", "--end-of-options", base+"..."+head, "--")
	if err != nil {
		return nil, fmt.Errorf("git diff %s...%s: %w", base, head, err)
	}
	return strings.FieldsFunc(out, func(r rune) bool { return r == 0 }), nil
}

func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	// #nosec G204 G702 -- fixed git binary, no shell; callers pass a fixed subcommand and put refs after --end-of-options.
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		err = errors.New(strings.TrimSpace(string(exitErr.Stderr)))
	}
	return string(out), err
}
