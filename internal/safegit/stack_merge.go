package safegit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// errRebaseStack goes with a freshness error in a stack, where the branch update
// that such an error talks about is never made.
var errRebaseStack = errors.New("safe-merge doesn't update a branch in a stack: rebase the stack with GitHub's " +
	"\"Rebase stack\" button or `gh stack rebase`, and wait for its checks")

// stackedPR is one entry of the provider's stack, listed from the bottom up.
type stackedPR struct {
	Number   int    `json:"number"`
	State    string `json:"state"`
	MergedAt string `json:"merged_at"`
	Head     struct {
		SHA string `json:"sha"`
	} `json:"head"`

	// baseRef is the branch that the gates saw the pull request aimed at.
	baseRef string
}

// lowerUnmerged returns the open pull requests below prNum in its stack, from
// the bottom up. They are what GitHub merges along with it.
func lowerUnmerged(payload []byte, stackNumber, prNum int, headSHA string) ([]stackedPR, error) {
	var stack struct {
		Number       int         `json:"number"`
		PullRequests []stackedPR `json:"pull_requests"`
	}
	if err := json.Unmarshal(payload, &stack); err != nil {
		return nil, fmt.Errorf("parsing stack %d: %w", stackNumber, err)
	}
	if stack.Number != stackNumber {
		return nil, fmt.Errorf("parsing stack %d: the reply is for stack %d", stackNumber, stack.Number)
	}
	var lower []stackedPR
	for _, pr := range stack.PullRequests {
		if pr.Number == prNum {
			if pr.Head.SHA != headSHA {
				return nil, fmt.Errorf("stack %d holds PR #%d at head %s, not the gated %s; retry", stackNumber, prNum, pr.Head.SHA, headSHA)
			}
			return lower, nil
		}
		switch {
		case pr.Number <= 0 || pr.Head.SHA == "":
			return nil, fmt.Errorf("parsing stack %d: an entry has no number or head", stackNumber)
		case pr.MergedAt != "":
		case pr.State == "open":
			lower = append(lower, pr)
		default:
			return nil, fmt.Errorf("PR #%d below it is %s without being merged; take it out of stack %d first", pr.Number, pr.State, stackNumber)
		}
	}
	return nil, fmt.Errorf("parsing stack %d: PR #%d is not in it", stackNumber, prNum)
}

func fetchLowerUnmerged(ctx context.Context, repo string, stackNumber, prNum int, headSHA string) ([]stackedPR, error) {
	repoPath, err := escapedRepoPath(repo)
	if err != nil {
		return nil, err
	}
	probeCtx, cancel := context.WithTimeout(ctx, stackProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, "gh", "api", fmt.Sprintf("repos/%s/stacks/%d", repoPath, stackNumber))
	cmd.WaitDelay = stackProbeWaitDelay
	out, err := runCommand(cmd)
	if err != nil {
		if ctxErr := probeCtx.Err(); ctxErr != nil {
			err = ctxErr
		}
		if providerAuthDenied(err) {
			return nil, fmt.Errorf("reading stack %d: %w: %w", stackNumber, errProviderAuthDenied, err)
		}
		return nil, fmt.Errorf("reading stack %d: %w", stackNumber, err)
	}
	return lowerUnmerged(out, stackNumber, prNum, headSHA)
}

// checkLowerStack gates every pull request that the merge would land besides
// the requested one, and returns them.
//
// GitHub merges a stack from the bottom, so merging one pull request merges all
// the open ones below it. It checks its own branch rules on each, but knows
// nothing of soak time, expected reviewers or who may merge a change. So the
// caller has to ask for the whole stack, and each part passes the same gates as
// it would alone.
func checkLowerStack(ctx context.Context, cfg MergeConfig, now time.Time, stackNumber int, headSHA string) ([]stackedPR, error) {
	lower, err := fetchLowerUnmerged(ctx, cfg.Repo, stackNumber, cfg.PRNumber, headSHA)
	if err != nil || len(lower) == 0 {
		return nil, err
	}
	names := make([]string, len(lower))
	for i, pr := range lower {
		names[i] = fmt.Sprintf("#%d", pr.Number)
	}
	list := strings.Join(names, ", ")
	if !cfg.Stack {
		return nil, fmt.Errorf("GitHub would also merge %s from below PR #%d in its stack; "+
			"use --stack to check and merge them together, or merge %s first", list, cfg.PRNumber, names[0])
	}
	fmt.Fprintf(os.Stderr, "safe-merge: PR #%d merges together with %s\n", cfg.PRNumber, list)

	for i, pr := range lower {
		part := cfg
		part.PRNumber = pr.Number
		part.ExpectedBase, part.ExpectedHead = "", "" // they describe the requested one
		state, err := checkPullRequestGates(ctx, part, now)
		if err != nil {
			return nil, fmt.Errorf("PR #%d below it: %w", pr.Number, err)
		}
		if state.HeadRefOid != pr.Head.SHA {
			return nil, fmt.Errorf("PR #%d moved from head %s to %s while it was checked; retry", pr.Number, pr.Head.SHA, state.HeadRefOid)
		}
		lower[i].baseRef = state.BaseRefName
	}
	fmt.Fprintf(os.Stderr, "safe-merge: ✓ every gate passes on %s too\n", list)
	return lower, nil
}

// checkLowerFreshness proves that every lower pull request contains its base. It
// goes from the top down, so that the lowest one, the only one on the target
// branch, is compared with it by the last provider read before the merge.
func checkLowerFreshness(ctx context.Context, repo string, gated gatedMerge) error {
	for _, pr := range slices.Backward(gated.lower) {
		live, err := checkBranchFreshness(ctx, pr.Number, repo, pr.baseRef, pr.Head.SHA, true)
		if err == nil {
			err = gated.confirmReviewed(pr.Number, live)
		}
		if err != nil {
			return fmt.Errorf("PR #%d below it: %w", pr.Number, err)
		}
	}
	return nil
}

// checkStackGate runs checkLowerStack as a gate. A pull request outside a stack
// (stackNumber 0) has nothing below it.
func checkStackGate(ctx context.Context, cfg MergeConfig, now time.Time, stackNumber int, headSHA string) ([]stackedPR, error) {
	if stackNumber == 0 {
		return nil, nil
	}
	var lower []stackedPR
	if err := runGate(ctx, "stack", func() error {
		var err error
		lower, err = checkLowerStack(ctx, cfg, now, stackNumber, headSHA)
		return err
	}); err != nil {
		appendAuditEntry(cfg.Repo, cfg.PRNumber, "gate_check", "stack: "+err.Error())
		return nil, fmt.Errorf("stack gate: %w", err)
	}
	return lower, nil
}

// reportLowerMerged records the pull requests that a merge landed besides the
// requested one.
func reportLowerMerged(cfg MergeConfig, lower []stackedPR) {
	for _, pr := range lower {
		appendAuditEntry(cfg.Repo, pr.Number, "merged",
			fmt.Sprintf("merged with its stack through PR #%d (head=%s)", cfg.PRNumber, pr.Head.SHA))
		fmt.Fprintf(os.Stderr, "safe-merge: ✓ PR #%d merged with it\n", pr.Number)
	}
}
