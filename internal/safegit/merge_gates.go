package safegit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// checkExpected refuses a pull request that changed since the caller checked it.
func checkExpected(cfg MergeConfig, st PRState) error {
	if cfg.ExpectedBase != "" && st.BaseRefName != cfg.ExpectedBase {
		return fmt.Errorf("PR #%d not ready: its target changed from %s to %s since the caller checked it",
			cfg.PRNumber, cfg.ExpectedBase, st.BaseRefName)
	}
	if cfg.ExpectedHead != "" && st.HeadRefOid != cfg.ExpectedHead {
		return fmt.Errorf("PR #%d not ready: its head moved from %s to %s since the caller checked it",
			cfg.PRNumber, cfg.ExpectedHead, st.HeadRefOid)
	}
	return nil
}

// checkStateGate is gate 0. It returns the state that later gates anchor to.
func checkStateGate(ctx context.Context, cfg MergeConfig) (PRState, error) {
	var attemptState PRState

	// Gate 0: deterministic PR state. Closed/merged, draft, and conflicts are
	// visible from one `gh pr view` and each has one exact fix, so fail fast
	// with that fix instead of arming auto-merge and letting the completion
	// wait time out 45 minutes later with no cause named. BEHIND is
	// deliberately NOT a fail here: safe-merge advances behind branches itself
	// (base-freshness gate, ce-gdy60), so failing early on it would defeat
	// that remediation; pr-blockers still reports BEHIND for diagnosis.
	if err := runGate(ctx, "state", func() error {
		st, err := FetchPRState(ctx, cfg.PRNumber, cfg.Repo)
		if err != nil {
			return err
		}
		attemptState = st
		if st.BaseRefName == "" {
			return fmt.Errorf("PR #%d state omitted baseRefName; cannot anchor target branch", cfg.PRNumber)
		}
		if s := strings.ToUpper(st.State); s != "OPEN" {
			return fmt.Errorf("PR #%d is %s; nothing to merge", cfg.PRNumber, s)
		}
		if err := checkExpected(cfg, st); err != nil {
			return err
		}
		var lines []string
		for _, b := range StateBlockers(st, cfg.Repo) {
			if b.Code == BlockBehind {
				continue
			}
			lines = append(lines, fmt.Sprintf("  • %s: %s\n    fix: %s", b.Code, b.Detail, b.Fix))
		}
		if len(lines) == 0 {
			return nil
		}
		return fmt.Errorf("PR state blocks merging:\n%s", strings.Join(lines, "\n"))
	}); err != nil {
		appendAuditEntry(cfg.Repo, cfg.PRNumber, "gate_check", "state: "+err.Error())
		fmt.Fprintf(os.Stderr, "safe-merge: guidance: run `pr-blockers %d --repo %s` for the full diagnosis\n", cfg.PRNumber, cfg.Repo)
		return attemptState, fmt.Errorf("state gate: %w", err)
	}
	fmt.Fprintln(os.Stderr, "safe-merge: ✓ PR state mergeable (open, not draft, no conflicts)")
	return attemptState, nil
}

// checkCIGate is gate 1, with the flake valve.
func checkCIGate(ctx context.Context, cfg MergeConfig, baseRef string) error {
	// Gate 1: every provider-effective required CI check must pass.
	if err := runGate(ctx, "ci", func() error {
		return checkAllCIContextForBase(ctx, cfg.PRNumber, cfg.Repo, baseRef)
	}); err != nil {
		// P4 flake valve: when flaky_checks are configured, give a failing
		// flaky check one sanctioned rerun before treating it as a real block.
		// The valve has the final say only when it actually finds a failing
		// check; if CI failed for another reason (e.g. still-pending checks),
		// the valve returns nil and we surface the original CI error.
		if cfg.config != nil && len(cfg.config.FlakyChecks) > 0 {
			if fvErr := runGate(ctx, "flake", func() error {
				return checkFlakeValve(cfg.PRNumber, cfg.Repo, cfg.config, cfg.flakeRetries())
			}); fvErr != nil {
				appendAuditEntry(cfg.Repo, cfg.PRNumber, "gate_check", "flake-valve: "+fvErr.Error())
				fmt.Fprintln(os.Stderr, "safe-merge: flake valve: "+fvErr.Error())
				return fmt.Errorf("flake-valve gate: %w", fvErr)
			}
		}
		appendAuditEntry(cfg.Repo, cfg.PRNumber, "gate_check", "CI: "+err.Error())
		fmt.Fprintf(os.Stderr, "safe-merge: guidance: run `gh pr checks %d --repo %s --watch`\n", cfg.PRNumber, cfg.Repo)
		return fmt.Errorf("CI gate: %w", err)
	}
	fmt.Fprintln(os.Stderr, "safe-merge: ✓ all provider-required CI checks pass")
	return nil
}

// checkFreshnessGate is gate 5, the last provider read before the merge.
func checkFreshnessGate(ctx context.Context, cfg MergeConfig, gated gatedMerge) error {
	baseRef, headSHA, stacked := gated.state.BaseRefName, gated.state.HeadRefOid, gated.stacked
	// Gate 5: independently resolve the live base and prove it is an ancestor of
	// the exact gated head. Running this last means a branch update and subsequent
	// CI cycle are only ever requested for a PR that cleared every other gate.
	// A PR in a stack is never updated, the lowest one included: that adds a
	// merge commit, and a stack has to be linear to merge.
	var liveBase liveBaseSnapshot
	if err := runGate(ctx, "freshness", func() error {
		var err error
		liveBase, err = checkBranchFreshness(ctx, cfg.PRNumber, cfg.Repo,
			baseRef, headSHA, cfg.DryRun || stacked)
		if err != nil {
			return err
		}
		if err := gated.confirmReviewed(cfg.PRNumber, liveBase); err != nil {
			return err
		}
		return checkLowerFreshness(ctx, cfg.Repo, gated)
	}); err != nil {
		if errors.Is(err, ErrBranchUpdateRequested) {
			appendAuditEntry(cfg.Repo, cfg.PRNumber, "branch_update_requested",
				fmt.Sprintf("requested live-base update from head=%s", headSHA))
			fmt.Fprintf(os.Stderr,
				"safe-merge: ↻ PR #%d did not contain its live base; provider update requested\n"+
					"safe-merge: guidance: wait for the update and required checks, then re-run with --watch\n",
				cfg.PRNumber)
			return err
		}
		appendAuditEntry(cfg.Repo, cfg.PRNumber, "gate_check", "freshness: "+err.Error())
		if stacked && isStaleHead(err) {
			err = errors.Join(err, errRebaseStack)
		}
		return fmt.Errorf("base-freshness gate: %w", err)
	}
	fmt.Fprintf(os.Stderr, "safe-merge: ✓ snapshot: head %s contains live base %s@%s\n",
		headSHA, liveBase.Branch, liveBase.OID)
	return nil
}

// checkPullRequestGates runs every gate that judges one pull request by itself:
// state, CI, review threads, soak time, expected reviewers and the provider's
// own word. The base-freshness gate is separate, because it must stay the last
// provider read before the merge.
func checkPullRequestGates(ctx context.Context, cfg MergeConfig, now time.Time) (PRState, error) {
	fmt.Fprintf(os.Stderr, "safe-merge: checking PR #%d in %s\n", cfg.PRNumber, cfg.Repo)

	attemptState, err := checkStateGate(ctx, cfg)
	if err != nil {
		return attemptState, err
	}
	if err := checkCIGate(ctx, cfg, attemptState.BaseRefName); err != nil {
		return attemptState, err
	}

	// Gate 2: no unresolved review threads.
	if cfg.SkipReviewCheck {
		appendAuditEntry(cfg.Repo, cfg.PRNumber, "gate_check", "threads: SKIPPED via --skip-review-check")
		fmt.Fprintln(os.Stderr, "safe-merge: ⚠ review-thread gate skipped (--skip-review-check)")
	} else {
		if err := runGate(ctx, "threads", func() error { return checkReviewThreads(ctx, cfg.PRNumber, cfg.Repo) }); err != nil {
			appendAuditEntry(cfg.Repo, cfg.PRNumber, "gate_check", "threads: "+err.Error())
			fmt.Fprint(os.Stderr, threadRemediationGuidance(cfg.Repo, cfg.PRNumber))
			return attemptState, fmt.Errorf("review-thread gate: %w", err)
		}
		fmt.Fprintln(os.Stderr, "safe-merge: ✓ no unresolved review threads")
	}

	// Gate 3: minimum soak time + bot review.
	if err := runGate(ctx, "soak", func() error { return checkSoak(cfg.PRNumber, cfg.Repo, now) }); err != nil {
		appendAuditEntry(cfg.Repo, cfg.PRNumber, "gate_check", "soak: "+err.Error())
		return attemptState, fmt.Errorf("soak gate: %w", err)
	}
	fmt.Fprintln(os.Stderr, "safe-merge: ✓ soak time OK")

	// Gate 4 (P4): expected reviewers must have a review newer than the head
	// push. Runs only when .safe-merge.yml lists expected_reviewers; otherwise
	// the built-in soak gate's bot check is the only reviewer requirement.
	if cfg.config != nil && len(cfg.config.ExpectedReviewers) > 0 {
		if err := runGate(ctx, "reviewers", func() error {
			return checkExpectedReviewers(cfg.PRNumber, cfg.Repo, cfg.config.ExpectedReviewers, now)
		}); err != nil {
			appendAuditEntry(cfg.Repo, cfg.PRNumber, "gate_check", "reviewers: "+err.Error())
			fmt.Fprintf(os.Stderr, "safe-merge: guidance: expected reviewers (%s) must review the latest push\n",
				reviewerLogins(cfg.config.ExpectedReviewers))
			return attemptState, fmt.Errorf("expected-reviewer gate: %w", err)
		}
		fmt.Fprintln(os.Stderr, "safe-merge: ✓ expected reviewers have fresh reviews")
	}

	if attemptState.HeadRefOid == "" || attemptState.HeadRefName == "" {
		return attemptState, fmt.Errorf("state gate returned no headRefOid or headRefName; cannot anchor merge")
	}

	if err := runGate(ctx, "provider", func() error {
		return checkProviderAgreement(ctx, cfg.PRNumber, cfg.Repo)
	}); err != nil {
		appendAuditEntry(cfg.Repo, cfg.PRNumber, "gate_check", "provider: "+err.Error())
		return attemptState, fmt.Errorf("provider-agreement gate: %w", err)
	}
	return attemptState, nil
}

// gatedMerge is what the gates before base freshness agreed to.
type gatedMerge struct {
	state   PRState
	stacked bool
	lower   []stackedPR // open pull requests that merge along with this one

	// reviewed is the base and head the required personas read, by pull request.
	// It is nil when no persona is required.
	reviewed map[int]liveBaseSnapshot
}

// maxGatePasses bounds how often a new review sends checkGates back to the
// start. The second pass finds that review on record, unless the pull request
// changed meanwhile.
const maxGatePasses = 3

// checkGates runs every gate but base freshness, with the required personas
// last, so a model is only asked about a merge that is otherwise ready. A
// persona can read for minutes, in which a check can fail, a review thread can
// open or a pull request can join the stack. So after a new review every gate
// runs again.
func checkGates(ctx context.Context, cfg MergeConfig, now time.Time) (gatedMerge, error) {
	for range maxGatePasses {
		var gated gatedMerge
		var err error
		if gated.state, err = checkPullRequestGates(ctx, cfg, now); err != nil {
			return gated, err
		}
		// Runs before Gate 5 so no provider round trip separates the freshness
		// proof from the merge. See resolveMergeTransport.
		stackNumber, err := resolveMergeTransport(ctx, cfg.PRNumber, cfg.Repo)
		if err != nil {
			return gated, err
		}
		gated.stacked = stackNumber != 0
		if gated.lower, err = checkStackGate(ctx, cfg, now, stackNumber, gated.state.HeadRefOid); err != nil {
			return gated, err
		}
		asked, err := checkPersonaGate(ctx, cfg, now, &gated)
		if err != nil || !asked {
			return gated, err
		}
		fmt.Fprintln(os.Stderr, "safe-merge: a persona has just read the changes; checking every gate again")
	}
	return gatedMerge{}, fmt.Errorf("%w: PR #%d kept changing while the personas were reading; retry", ErrPersonaGate, cfg.PRNumber)
}
