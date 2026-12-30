// Package safegit merge.go provides the safe-merge gate that enforces AGENTS.md
// principle 9: an atomic, vetted wrapper for PR merges that cannot be bypassed.
//
// Required before any merge:
//   - All effective required CI checks pass (discovery failure gates every
//     reported check rather than weakening the boundary)
//   - No unresolved review threads exist
//   - Minimum soak: head commit is at least 5 minutes old
//
// After merge: worktree + branch are cleaned up automatically.
package safegit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// tracerName is the OTel tracer name for the safe-merge gate. Spans started
// under it are no-ops unless a collector is configured via
// OTEL_EXPORTER_OTLP_ENDPOINT (see pkg/otelsetup); cmd/safe-merge calls
// InitTracer to wire one up.
const tracerName = "safe-merge"

// MinSoak is the minimum age the head commit must be before merging.
const MinSoak = 5 * time.Minute

// DefaultWatchTimeout is the default time limit for watch mode.
const DefaultWatchTimeout = 45 * time.Minute

// mergeConfirmationCommandTimeout bounds each exact-head provider query. A
// provider merge can be accepted immediately before caller cancellation kills
// the local gh process, so one bounded query must remain possible afterward.
const mergeConfirmationCommandTimeout = 30 * time.Second

// mergeConfirmationCommandWaitDelay bounds pipe draining if a provider-query
// descendant outlives the direct gh process while retaining stdout or stderr.
const mergeConfirmationCommandWaitDelay = time.Second

// MergeConfig holds options for a safe merge.
type MergeConfig struct {
	PRNumber      int
	Repo          string        // "owner/repo"
	Now           time.Time     // injectable for tests; zero → time.Now()
	DryRun        bool          // check gates but do not execute merge
	Watch         bool          // poll until gates pass or WatchTimeout elapses
	WatchTimeout  time.Duration // zero → DefaultWatchTimeout
	WatchInterval time.Duration // poll interval in watch mode; zero → 30s

	// SkipReviewCheck bypasses the unresolved-thread gate. Its use is audited.
	// Intended only for emergency merges where manual thread resolution is not
	// possible. Prefer resolving threads via resolve-review-threads instead.
	SkipReviewCheck bool

	// Stack allows a merge that also lands the unmerged pull requests below
	// this one. GitHub always merges those with it, so without Stack a pull
	// request that has any is refused.
	Stack bool

	// ConfigPath overrides where the P4 .safe-merge.yml is read from. Empty →
	// look for ConfigFileName at the repo root; absent there → P4 gates skipped.
	ConfigPath string

	// config is the loaded P4 config (nil/empty → P4 gates skipped). flakeState
	// tracks per-check reruns across watch attempts so max_retries is honoured,
	// and does so for each PR, since a stack merge judges more than one.
	// Both are populated by SafeMergeContext; flakeState is a reference type so
	// it survives the by-value copy into watchMerge/attemptMerge.
	config     *Config
	flakeState map[int]map[string]int
}

// flakeRetries returns the rerun counts of cfg.PRNumber, which stay the same map
// for the whole run.
func (cfg MergeConfig) flakeRetries() map[string]int {
	if cfg.flakeState == nil {
		return map[string]int{} // Only without SafeMergeContext, in tests.
	}
	if cfg.flakeState[cfg.PRNumber] == nil {
		cfg.flakeState[cfg.PRNumber] = map[string]int{}
	}
	return cfg.flakeState[cfg.PRNumber]
}

// AuditEntry is written to the JSONL audit log on each merge attempt.
type AuditEntry struct {
	Timestamp string `json:"timestamp"`
	PR        int    `json:"pr"`
	Repo      string `json:"repo"`
	Event     string `json:"event"` // "gate_check", "merged", "dry_run", "timeout", "error"
	Detail    string `json:"detail,omitempty"`
}

// ErrMergeNotRequested marks a SafeMerge failure that happened before the
// provider merge command ran, so the provider was never asked to merge. Any
// other failure may follow an accepted merge request.
var ErrMergeNotRequested = errors.New("merge not requested")

// mergeNotRequestedError keeps the original message, so callers that match on
// a gate's wording still see it, and adds ErrMergeNotRequested to the chain.
type mergeNotRequestedError struct{ err error }

func (e *mergeNotRequestedError) Error() string { return e.err.Error() }
func (e *mergeNotRequestedError) Unwrap() []error {
	return []error{e.err, ErrMergeNotRequested}
}

func markMergeNotRequested(err error) error {
	if err == nil || errors.Is(err, ErrMergeNotRequested) {
		return err
	}
	return &mergeNotRequestedError{err: err}
}

func stoppedBeforeRequest(pr int, err error) error {
	if err == nil {
		return nil
	}
	reason := strings.Join(strings.Fields(err.Error()), " ")
	target := ""
	if pr > 0 {
		target = fmt.Sprintf("PR #%d ", pr)
	}
	fmt.Fprintf(os.Stderr, "safe-merge: ✗ %sstopped before the merge request: %s\n", target, reason)
	return markMergeNotRequested(err)
}

// SafeMerge gates and executes a squash-merge of the given PR.
//
// When cfg.Watch is true, it polls the gates until they pass or cfg.WatchTimeout
// elapses. When cfg.DryRun is true, it checks gates but does not execute the merge.
// Results are appended to the JSONL audit log in ~/.local/state/dear-agent/.
//
// It is a thin wrapper over SafeMergeContext with a background context, kept for
// callers that do not carry a trace context.
func SafeMerge(cfg MergeConfig) error {
	return SafeMergeContext(context.Background(), cfg)
}

// SafeMergeContext is SafeMerge with an explicit context for trace propagation.
// It opens a parent "safemerge.attempt"/"safemerge.watch" span; per-gate child
// spans (ci, threads, soak, merge) hang off it so a Jaeger trace shows exactly
// which gate blocked a merge and how long each took.
func SafeMergeContext(ctx context.Context, cfg MergeConfig) error {
	if cfg.PRNumber <= 0 {
		return stoppedBeforeRequest(cfg.PRNumber, errors.New("--pr must be a positive integer"))
	}
	if cfg.Repo == "" {
		return stoppedBeforeRequest(cfg.PRNumber, errors.New("--repo is required (owner/repo format)"))
	}
	if _, err := escapedRepoPath(cfg.Repo); err != nil {
		return stoppedBeforeRequest(cfg.PRNumber, fmt.Errorf("--repo must be in owner/repo format: %w", err))
	}

	// Load the optional P4 config once, up front, so a malformed .safe-merge.yml
	// fails loudly before any gate runs (and isn't re-read every watch attempt).
	loaded, err := LoadConfig(repoRoot(), cfg.ConfigPath)
	if err != nil {
		return stoppedBeforeRequest(cfg.PRNumber, fmt.Errorf("loading %s: %w", ConfigFileName, err))
	}
	cfg.config = loaded
	cfg.flakeState = map[int]map[string]int{}

	if cfg.Watch {
		return watchMerge(ctx, cfg)
	}
	return attemptMerge(ctx, cfg)
}

// watchMerge polls the merge gates until they pass or the timeout elapses.
func watchMerge(ctx context.Context, cfg MergeConfig) error {
	return watchMergeWithAttempt(ctx, cfg, attemptMerge)
}

func watchMergeWithAttempt(
	ctx context.Context,
	cfg MergeConfig,
	attemptFn func(context.Context, MergeConfig) error,
) error {
	timeout := cfg.WatchTimeout
	if timeout == 0 {
		timeout = DefaultWatchTimeout
	}
	interval := cfg.WatchInterval
	if interval == 0 {
		interval = 30 * time.Second
	}

	ctx, span := otel.Tracer(tracerName).Start(ctx, "safemerge.watch",
		trace.WithAttributes(
			attribute.Int("pr.number", cfg.PRNumber),
			attribute.String("pr.repo", cfg.Repo),
		))
	defer span.End()

	deadline := time.Now().Add(timeout)
	watchCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	watchError := func(lastErr error) error {
		// A caller-owned deadline/cancellation is not this watch operation's
		// configured timeout and must retain its original context identity.
		if parentErr := ctx.Err(); parentErr != nil {
			return fmt.Errorf("watch canceled: %w", parentErr)
		}
		ctxErr := watchCtx.Err()
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			if lastErr == nil {
				lastErr = ctxErr
			}
			appendAuditEntry(cfg.Repo, cfg.PRNumber, "timeout", lastErr.Error())
			return fmt.Errorf("watch timeout after %s: last error: %w", timeout, lastErr)
		}
		return fmt.Errorf("watch canceled: %w", ctxErr)
	}
	contextResult := func(lastErr error) error {
		result := watchError(lastErr)
		if lastErr == nil {
			return stoppedBeforeRequest(cfg.PRNumber, result)
		}
		if errors.Is(lastErr, ErrMergeNotRequested) {
			// The gate already reported the reason. Retain the caller's
			// cancellation identity as well as the no-request marker.
			return markMergeNotRequested(result)
		}
		return result
	}
	attemptNumber := 0
	for {
		if watchCtx.Err() != nil {
			return contextResult(nil)
		}
		attemptNumber++
		fmt.Fprintf(os.Stderr, "safe-merge: watch attempt %d (timeout in %s)…\n",
			attemptNumber, time.Until(deadline).Round(time.Second))

		err := attemptFn(watchCtx, cfg)
		if err == nil {
			span.SetAttributes(attribute.Int("watch.attempts", attemptNumber))
			return nil
		}
		// Once the provider reports a different head, retrying the whole merge
		// transaction would cross the exact-head safety boundary and discard the
		// retained cleanup root. Surface the terminal mismatch immediately.
		if errors.Is(err, errMergeHeadChanged) {
			return err
		}
		// A denied credential answers every retry the same way, so rerunning
		// the gates only repeats denied provider requests until the timeout.
		if errors.Is(err, errProviderAuthDenied) {
			return err
		}
		if watchCtx.Err() != nil {
			return contextResult(err)
		}

		// Watch retries gates. Once a merge request may have reached the
		// provider, the transaction has already polled for confirmation.
		// A new gate failure cannot establish that no request was sent.
		if cfg.DryRun || !errors.Is(err, ErrMergeNotRequested) {
			return err
		}

		fmt.Fprintf(os.Stderr, "safe-merge: gates not ready (%v); retrying in %s\n", err, interval)
		select {
		case <-watchCtx.Done():
			return contextResult(err)
		case <-time.After(interval):
		}
	}
}

// runGate executes a named merge gate inside a child span so a trace shows
// which gate ran, how long it took, and whether it blocked the merge.
func runGate(ctx context.Context, name string, fn func() error) error {
	_, span := otel.Tracer(tracerName).Start(ctx, "safemerge.gate."+name)
	defer span.End()
	err := fn()
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	return err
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
func checkFreshnessGate(ctx context.Context, cfg MergeConfig, baseRef, headSHA string, stacked bool, lower []stackedPR) error {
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
		return checkLowerFreshness(ctx, cfg.Repo, lower)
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
		if stacked {
			err = errors.Join(err, errRebaseStack)
		}
		return fmt.Errorf("base-freshness gate: %w", err)
	}
	fmt.Fprintf(os.Stderr, "safe-merge: ✓ snapshot: head %s contains live base %s@%s\n",
		headSHA, liveBase.Branch, liveBase.OID)
	return nil
}

// mergeFailureError records why the merge transaction failed and names it.
func mergeFailureError(cfg MergeConfig, failure *providerMergeFailure, transport string) error {
	switch failure.stage {
	case providerMergePreparationStage:
		appendAuditEntry(cfg.Repo, cfg.PRNumber, "error", "preparing merge: "+failure.err.Error())
		return fmt.Errorf("preparing merge: %w", failure.err)
	case providerMergeCommandStage:
		appendAuditEntry(cfg.Repo, cfg.PRNumber, "error", "merge failed: "+failure.err.Error())
		return fmt.Errorf("%s failed: %w", transport, failure.err)
	case providerMergeConfirmationStage:
		appendAuditEntry(cfg.Repo, cfg.PRNumber, "merge_pending", failure.err.Error())
		return failure.err
	default:
		return fmt.Errorf("provider merge transaction: %w", failure.err)
	}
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

// attemptMerge checks all gates and, unless DryRun is set, executes the merge.
func attemptMerge(ctx context.Context, cfg MergeConfig) (retErr error) {
	now := cfg.Now
	if now.IsZero() {
		now = time.Now()
	}

	ctx, span := otel.Tracer(tracerName).Start(ctx, "safemerge.attempt",
		trace.WithAttributes(
			attribute.Int("pr.number", cfg.PRNumber),
			attribute.String("pr.repo", cfg.Repo),
			attribute.Bool("dry_run", cfg.DryRun),
		))
	// A gate or local preparation failure proves no merge request was
	// issued. A command or confirmation error may follow an accepted request.
	mergeRequested := false
	defer func() {
		if retErr != nil && !mergeRequested {
			retErr = stoppedBeforeRequest(cfg.PRNumber, retErr)
		}
		if retErr != nil {
			span.SetStatus(codes.Error, retErr.Error())
		}
		span.End()
	}()

	attemptState, err := checkPullRequestGates(ctx, cfg, now)
	if err != nil {
		return err
	}
	headInfo := prHeadResult{SHA: attemptState.HeadRefOid, Branch: attemptState.HeadRefName, Repo: attemptState.HeadRepo()}

	// Runs before Gate 5 so no provider round trip separates the freshness
	// proof from the merge. See resolveMergeTransport.
	stackNumber, err := resolveMergeTransport(ctx, cfg.PRNumber, cfg.Repo)
	if err != nil {
		return err
	}
	stacked := stackNumber != 0
	lower, err := checkStackGate(ctx, cfg, now, stackNumber, headInfo.SHA)
	if err != nil {
		return err
	}
	if err := checkFreshnessGate(ctx, cfg, attemptState.BaseRefName, headInfo.SHA, stacked, lower); err != nil {
		return err
	}

	if cfg.DryRun {
		appendAuditEntry(cfg.Repo, cfg.PRNumber, "dry_run", "all gates passed; merge skipped")
		fmt.Fprintln(os.Stderr, "safe-merge: dry-run — all gates passed; no merge executed")
		return nil
	}

	// Execute the merge, inside its own span.
	_, mergeSpan := otel.Tracer(tracerName).Start(ctx, "safemerge.merge")
	defer mergeSpan.End()

	fmt.Fprintf(os.Stderr, "safe-merge: merging PR #%d (squash)…\n", cfg.PRNumber)
	mergeSpan.SetAttributes(attribute.String("pr.head_sha", headInfo.SHA))

	mergeArgs := mergeArgsForTransport(stacked, cfg.PRNumber, cfg.Repo, headInfo.SHA)
	mergeSpan.SetAttributes(attribute.Bool("pr.stacked", stacked))
	if stacked {
		fmt.Fprintln(os.Stderr, "safe-merge: PR is part of a stack — using the asynchronous REST merge")
	}
	confirm := func() error {
		return confirmMergedWithin(ctx, mergeConfirmationCommandTimeout,
			cfg.PRNumber, cfg.Repo, headInfo.SHA, transportName(stacked))
	}
	confirmCompletion := func() error {
		// Keep provider acceptance, exact-head polling, and cleanup in one
		// transaction so a pending merge cannot discard the retained local root.
		// Success from `gh pr merge --auto` only means it was queued.
		return waitForMergeCompletion(ctx, cfg.WatchTimeout, cfg.WatchInterval, confirm)
	}
	probeIndeterminate := indeterminateProbe(ctx, cfg.WatchInterval, confirm)
	failure := runProviderMergeTransaction(
		ctx,
		headInfo.Branch,
		mergeArgs,
		confirmCompletion,
		func() {
			appendAuditEntry(cfg.Repo, cfg.PRNumber, "merged",
				fmt.Sprintf("squash merge complete (head=%s)", headInfo.SHA))
			fmt.Fprintln(os.Stderr, "safe-merge: ✓ merge complete")
			reportLowerMerged(cfg, lower)
			// The REST routes carry no --delete-branch. safe-merge does not
			// delete the remote head itself: the provider offers no atomic
			// conditional delete, and a fork's head lives in another repository.
			// Report instead, so a surviving branch is visible rather than
			// silently left behind or unsafely removed.
			if stacked || RESTOnlySession() {
				reportRemoteHeadRetention(ctx, headInfo.Repo, headInfo.Branch)
			}
		},
		probeIndeterminate,
	)
	mergeRequested = failure == nil || failure.stage != providerMergePreparationStage
	if failure != nil {
		mergeSpan.RecordError(failure.err)
		mergeSpan.SetStatus(codes.Error, failure.err.Error())
		return mergeFailureError(cfg, failure, transportName(stacked))
	}
	return nil
}

// appendAuditEntry writes a single JSON line to the safe-merge audit log.
// Failures are silently ignored so audit-log issues never block merges.
func appendAuditEntry(repo string, prNum int, event, detail string) {
	dir := auditLogDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "safe-merge-audit.jsonl"),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	// Closing a writable handle can surface deferred write errors (flush
	// failures, full disk). The audit log is non-fatal — never block a
	// merge on it — but a dropped close error means a silently corrupt log,
	// so log it via slog rather than discarding it.
	defer func() {
		if cerr := f.Close(); cerr != nil {
			slog.Warn("safe-merge: failed to close audit log", "error", cerr)
		}
	}()

	entry := AuditEntry{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		PR:        prNum,
		Repo:      repo,
		Event:     event,
		Detail:    detail,
	}
	b, _ := json.Marshal(entry)
	if _, werr := fmt.Fprintln(f, string(b)); werr != nil {
		slog.Warn("safe-merge: failed to write audit log entry", "error", werr)
	}
}

// auditLogDir returns the directory for the safe-merge audit log.
// Overridable via SAFE_MERGE_AUDIT_DIR environment variable for testing.
func auditLogDir() string {
	if d := os.Getenv("SAFE_MERGE_AUDIT_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "/tmp"
	}
	return filepath.Join(home, ".local", "state", "dear-agent")
}

// runCommand executes cmd, capturing stdout. On failure, stderr is appended to
// the error so callers get actionable context instead of a bare exit-code.
func runCommand(cmd *exec.Cmd) ([]byte, error) {
	return runCommandAllowExitCodes(cmd, nil)
}

// runCheckCommand accepts gh's documented check-status exits while still
// requiring a valid JSON response. gh pr checks exits 1 for failed checks and
// 8 for pending checks; neither means the query itself failed.
func runCheckCommand(cmd *exec.Cmd) ([]byte, error) {
	return runCommandAllowExitCodes(cmd, map[int]bool{1: true, 8: true})
}

func runCommandAllowExitCodes(cmd *exec.Cmd, allowed map[int]bool) ([]byte, error) {
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && allowed[exitErr.ExitCode()] && json.Valid(out) {
			return out, nil
		}
		if se := strings.TrimSpace(stderr.String()); se != "" {
			return nil, fmt.Errorf("%w\nstderr: %s", err, se)
		}
		return nil, err
	}
	return out, nil
}

// BuildMergeArgs returns the full argv for the gh pr merge command, including
// the TOCTOU-preventing --match-head-commit flag and the policy-compatible
// auto/merge-queue path. Exported so tests can verify the safety flags are
// always present — removing the head anchor in PR #460 caused a P1 regression.
// Panics if headSHA is empty — the caller must resolve it first.
func BuildMergeArgs(prNum int, repo, headSHA string) []string {
	if headSHA == "" {
		panic("BuildMergeArgs: headSHA must not be empty — TOCTOU anchor requires a resolved SHA")
	}
	return []string{
		"gh", "pr", "merge",
		fmt.Sprintf("%d", prNum),
		"--repo", repo,
		"--squash",
		"--auto",
		"--delete-branch",
		"--match-head-commit", headSHA,
	}
}

// --- gate implementations ---

type checkRun struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// RequiredCheckStatus is the normalized state of a provider-required check.
type RequiredCheckStatus uint8

const (
	// RequiredCheckPending means a required check has not reached a terminal state.
	RequiredCheckPending RequiredCheckStatus = iota
	// RequiredCheckPassing means a required check completed acceptably.
	RequiredCheckPassing
	// RequiredCheckFailing means a required check completed unsuccessfully.
	RequiredCheckFailing
)

// RequiredCheck is a provider check after shared effective-policy
// reconciliation. It intentionally excludes advisory rollup history.
type RequiredCheck struct {
	Name   string
	Status RequiredCheckStatus
}

type requiredCheckProjection struct {
	Runs               []checkRun
	ProviderRuns       []checkRun
	AuthoritativeEmpty bool
	BaseBranch         string
}

type requiredStatusChecksResponse struct {
	Contexts []string `json:"contexts"`
	Checks   []struct {
		Context string `json:"context"`
		AppID   *int64 `json:"app_id"`
	} `json:"checks"`
}

type appliedBranchRule struct {
	Type       string `json:"type"`
	Parameters struct {
		RequiredStatusChecks []struct {
			Context       string `json:"context"`
			IntegrationID *int64 `json:"integration_id"`
		} `json:"required_status_checks"`
	} `json:"parameters"`
}

type requiredCheckIdentity struct {
	Context       string
	IntegrationID int64
	Scoped        bool
}

type requiredCheckPolicy struct {
	Identities           map[requiredCheckIdentity]bool
	HasRequiredWorkflows bool
}

type prBaseResult struct {
	BaseRefName string `json:"baseRefName"`
}

// discoverRequiredChecks returns the complete layered CI policy for the PR's
// base branch. Applied rulesets and classic branch protection are independent
// sources that GitHub layers, so both must be fetched successfully before any
// subset of checks can be trusted. A classic 404 is authoritative known-empty;
// every other discovery or parse failure blocks the merge.
func discoverRequiredChecks(repo, branch string) (requiredCheckPolicy, error) {
	return discoverRequiredChecksContext(context.Background(), repo, branch)
}

func discoverRequiredChecksContext(ctx context.Context, repo, branch string) (requiredCheckPolicy, error) {
	parts := strings.SplitN(repo, "/", 2)
	if len(parts) != 2 || branch == "" {
		return requiredCheckPolicy{}, fmt.Errorf("invalid required-check target %q branch %q", repo, branch)
	}

	// --paginate --slurp makes omission impossible when more than one API page
	// of rules applies. The parser expects one nested array per returned page.
	rulesOut, rulesErr := runCommand(promptDisabledGHCommandContext(ctx, "api", "--paginate", "--slurp",
		rulesBranchEndpoint(repo, branch),
	))
	var rulesPolicy requiredCheckPolicy
	if rulesErr == nil {
		var parseErr error
		rulesPolicy, parseErr = parseAppliedRulesRequiredChecks(rulesOut)
		if parseErr != nil {
			rulesErr = parseErr
		}
	}

	classicPolicy, classicErr := discoverClassicRequiredChecks(ctx, parts[0], parts[1], branch)
	if err := errors.Join(rulesErr, classicErr); err != nil {
		return requiredCheckPolicy{}, fmt.Errorf("discovering effective required checks: %w", err)
	}
	return mergeRequiredCheckPolicies(rulesPolicy, classicPolicy), nil
}

// discoverClassicRequiredChecks reads the classic branch-protection source. A
// 404 is authoritative known-empty; every other failure is returned.
func discoverClassicRequiredChecks(ctx context.Context, owner, name, branch string) (requiredCheckPolicy, error) {
	if RESTOnlySession() {
		return restClassicRequiredChecks(ctx, owner+"/"+name, branch)
	}
	out, err := runCommand(promptDisabledGHCommandContext(ctx, "api",
		fmt.Sprintf("repos/%s/%s/branches/%s/protection/required_status_checks", owner, name, url.PathEscape(branch)),
	))
	if err != nil {
		if isHTTPNotFound(err) {
			return requiredCheckPolicy{}, nil
		}
		return requiredCheckPolicy{}, err
	}
	return parseClassicRequiredChecks(out)
}

func rulesBranchEndpoint(repo, branch string) string {
	return fmt.Sprintf("repos/%s/rules/branches/%s?per_page=100", repo, url.PathEscape(branch))
}

func isHTTPNotFound(err error) bool {
	return err != nil && strings.Contains(err.Error(), "HTTP 404")
}

func parseClassicRequiredChecks(data []byte) (requiredCheckPolicy, error) {
	var resp requiredStatusChecksResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return requiredCheckPolicy{}, fmt.Errorf("parsing classic required checks: %w", err)
	}
	policy := newRequiredCheckPolicy()
	canonicalContexts := make(map[string]bool, len(resp.Checks))
	for _, c := range resp.Checks {
		policy.add(c.Context, c.AppID)
		if c.Context != "" {
			canonicalContexts[c.Context] = true
		}
	}
	for _, context := range resp.Contexts {
		if !canonicalContexts[context] {
			policy.add(context, nil)
		}
	}
	return policy, nil
}

func parseAppliedRulesRequiredChecks(data []byte) (requiredCheckPolicy, error) {
	var pages [][]appliedBranchRule
	if err := json.Unmarshal(data, &pages); err != nil {
		return requiredCheckPolicy{}, fmt.Errorf("parsing applied branch rules: %w", err)
	}
	if len(pages) == 0 {
		return requiredCheckPolicy{}, fmt.Errorf("parsing applied branch rules: reply has no pages")
	}
	policy := newRequiredCheckPolicy()
	for i, rules := range pages {
		if rules == nil {
			return requiredCheckPolicy{}, fmt.Errorf("parsing applied branch rules: page %d has no list", i+1)
		}
		for _, rule := range rules {
			switch rule.Type {
			case "":
				return requiredCheckPolicy{}, fmt.Errorf("parsing applied branch rules: a rule is missing its type")
			case "required_status_checks":
				for _, check := range rule.Parameters.RequiredStatusChecks {
					policy.add(check.Context, check.IntegrationID)
				}
			case "workflows", "required_workflows":
				policy.HasRequiredWorkflows = true
			}
		}
	}
	return policy, nil
}

func newRequiredCheckPolicy() requiredCheckPolicy {
	return requiredCheckPolicy{
		Identities: make(map[requiredCheckIdentity]bool),
	}
}

func (p *requiredCheckPolicy) add(context string, integrationID *int64) {
	if context == "" {
		return
	}
	identity := requiredCheckIdentity{Context: context}
	if integrationID != nil {
		identity.Scoped = true
		identity.IntegrationID = *integrationID
	}
	p.Identities[identity] = true
}

func (p requiredCheckPolicy) contexts() map[string]bool {
	contexts := make(map[string]bool, len(p.Identities))
	for identity := range p.Identities {
		contexts[identity.Context] = true
	}
	return contexts
}

func (p requiredCheckPolicy) ambiguousContexts() []string {
	counts := make(map[string]int, len(p.Identities))
	for identity := range p.Identities {
		counts[identity.Context]++
	}
	var ambiguous []string
	for context, count := range counts {
		if count > 1 {
			ambiguous = append(ambiguous, context)
		}
	}
	sort.Strings(ambiguous)
	return ambiguous
}

func mergeRequiredCheckPolicies(policies ...requiredCheckPolicy) requiredCheckPolicy {
	merged := newRequiredCheckPolicy()
	for _, policy := range policies {
		merged.HasRequiredWorkflows = merged.HasRequiredWorkflows || policy.HasRequiredWorkflows
		for identity := range policy.Identities {
			merged.Identities[identity] = true
		}
	}
	return merged
}

func fetchPRBaseBranchContext(ctx context.Context, prNum int, repo string) (string, error) {
	out, err := prViewJSON(ctx, prNum, repo, "baseRefName")
	if err != nil {
		return "", fmt.Errorf("gh pr view base branch failed: %w", err)
	}
	var result prBaseResult
	if err := json.Unmarshal(out, &result); err != nil {
		return "", fmt.Errorf("parsing PR base branch: %w", err)
	}
	if result.BaseRefName == "" {
		return "", fmt.Errorf("PR #%d has no baseRefName", prNum)
	}
	return result.BaseRefName, nil
}

func classifyProviderRequiredChecks(providerRequired []checkRun, policy requiredCheckPolicy) ([]checkRun, error) {
	if ambiguous := policy.ambiguousContexts(); len(ambiguous) > 0 {
		return nil, fmt.Errorf("multiple required integration identities share context text and cannot be proven independently: %s", strings.Join(ambiguous, ", "))
	}
	expected := policy.contexts()
	classified := append([]checkRun(nil), providerRequired...)
	seen := make(map[string]bool, len(providerRequired))
	for _, check := range providerRequired {
		if !expected[check.Name] {
			return nil, fmt.Errorf("provider reports required check %q absent from discovered branch policy", check.Name)
		}
		seen[check.Name] = true
	}
	for context := range expected {
		if !seen[context] {
			classified = append(classified, checkRun{Name: context, State: "pending"})
		}
	}
	return classified, nil
}

func projectRequiredCheckRuns(ctx context.Context, prNum int, repo string) (requiredCheckProjection, error) {
	baseBranch, err := fetchPRBaseBranchContext(ctx, prNum, repo)
	if err != nil {
		return requiredCheckProjection{}, err
	}
	policy, err := discoverRequiredChecksContext(ctx, repo, baseBranch)
	if err != nil {
		return requiredCheckProjection{}, err
	}
	if policy.HasRequiredWorkflows {
		return requiredCheckProjection{}, fmt.Errorf("required workflow rules apply to %s; safe-merge cannot yet prove missing workflow runs", baseBranch)
	}

	requiredOut, requiredErr := requiredChecksJSON(ctx, prNum, repo, policy)
	if requiredErr != nil {
		if len(policy.Identities) == 0 && isNoRequiredChecksReported(requiredErr) {
			return requiredCheckProjection{AuthoritativeEmpty: true, BaseBranch: baseBranch}, nil
		}
		return requiredCheckProjection{}, fmt.Errorf("provider required-check projection unavailable for %d configured identity requirement(s): %w", len(policy.Identities), requiredErr)
	}

	var providerRequired []checkRun
	if err := json.Unmarshal(requiredOut, &providerRequired); err != nil {
		return requiredCheckProjection{}, fmt.Errorf("parsing provider-required check output: %w", err)
	}
	if len(providerRequired) == 0 && len(policy.Identities) == 0 {
		return requiredCheckProjection{AuthoritativeEmpty: true, BaseBranch: baseBranch}, nil
	}
	requiredOnly, err := classifyProviderRequiredChecks(providerRequired, policy)
	if err != nil {
		return requiredCheckProjection{}, fmt.Errorf("reconciling provider-required checks with discovered policy: %w", err)
	}
	return requiredCheckProjection{Runs: requiredOnly, ProviderRuns: providerRequired, BaseBranch: baseBranch}, nil
}

func isNoRequiredChecksReported(err error) bool {
	if err == nil {
		return false
	}
	for line := range strings.SplitSeq(err.Error(), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "stderr:"))
		if strings.HasSuffix(line, "' branch") &&
			(strings.HasPrefix(line, "no checks reported on the '") ||
				strings.HasPrefix(line, "no required checks reported on the '")) {
			return true
		}
	}
	return false
}

// ProjectRequiredChecks resolves the complete layered branch policy, reconciles
// it with GitHub's integration-aware PR projection, and returns the normalized
// checks that mergeloop may use for repair classification. When policy is
// authoritatively empty, it preserves the merge gate's conservative fallback
// by returning every reported check.
func ProjectRequiredChecks(ctx context.Context, prNum int, repo string) ([]RequiredCheck, error) {
	projection, err := projectRequiredCheckRuns(ctx, prNum, repo)
	if err != nil {
		return nil, err
	}
	runs := projection.Runs
	if projection.AuthoritativeEmpty {
		runs, err = fetchAllCheckRuns(ctx, prNum, repo, true)
		if err != nil {
			return nil, err
		}
	}
	return normalizeRequiredChecks(runs), nil
}

func fetchAllCheckRuns(ctx context.Context, prNum int, repo string, allowNoChecks bool) ([]checkRun, error) {
	out, err := allChecksJSON(ctx, prNum, repo)
	if err != nil {
		if allowNoChecks && isNoRequiredChecksReported(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("gh pr checks failed: %w", err)
	}
	var checks []checkRun
	if err := json.Unmarshal(out, &checks); err != nil {
		return nil, fmt.Errorf("parsing all-check output: %w", err)
	}
	return checks, nil
}

func normalizeRequiredChecks(checks []checkRun) []RequiredCheck {
	normalized := make([]RequiredCheck, 0, len(checks))
	for _, check := range checks {
		normalized = append(normalized, RequiredCheck{
			Name:   check.Name,
			Status: requiredCheckStatus(check.State),
		})
	}
	return normalized
}

func informationalCheckRuns(allChecks, providerRequired []checkRun) []checkRun {
	requiredOccurrences := make(map[string]int, len(providerRequired))
	for _, check := range providerRequired {
		requiredOccurrences[check.Name+"\x00"+strings.ToUpper(check.State)]++
	}
	var informational []checkRun
	for _, check := range allChecks {
		key := check.Name + "\x00" + strings.ToUpper(check.State)
		if requiredOccurrences[key] > 0 {
			requiredOccurrences[key]--
			continue
		}
		informational = append(informational, check)
	}
	return informational
}

func requiredCheckStatus(state string) RequiredCheckStatus {
	switch strings.ToLower(state) {
	case "success", "pass", "neutral", "skipping", "skipped":
		return RequiredCheckPassing
	case "pending", "queued", "in_progress", "waiting", "requested", "expected":
		return RequiredCheckPending
	default:
		return RequiredCheckFailing
	}
}

func validateCheckRuns(checks []checkRun) error {
	var failing []string
	var pending []string
	for _, check := range checks {
		switch requiredCheckStatus(check.State) {
		case RequiredCheckPassing:
		case RequiredCheckPending:
			pending = append(pending, check.Name)
		case RequiredCheckFailing:
			failing = append(failing, fmt.Sprintf("%s (%s)", check.Name, check.State))
		}
	}
	if len(failing) > 0 {
		return fmt.Errorf("checks failed: %s", strings.Join(failing, ", "))
	}
	if len(pending) > 0 {
		return fmt.Errorf("checks still pending: %s", strings.Join(pending, ", "))
	}
	return nil
}

// parseCheckRuns validates that every check in the JSON input has passed.
// The input is expected to already be filtered to the desired set (required
// checks only in production; all checks in unit tests). Exported for testing.
func parseCheckRuns(data []byte) error {
	var checks []checkRun
	if err := json.Unmarshal(data, &checks); err != nil {
		return fmt.Errorf("parsing check output: %w", err)
	}
	return validateCheckRuns(checks)
}

type prViewResult struct {
	HeadRefOid string `json:"headRefOid"`
	Commits    []struct {
		CommittedDate time.Time `json:"committedDate"`
	} `json:"commits"`
}

func checkSoak(prNum int, repo string, now time.Time) error {
	out, err := prViewJSON(context.Background(), prNum, repo, "headRefOid,commits")
	if err != nil {
		return fmt.Errorf("gh pr view failed: %w", err)
	}
	return parseSoak(out, now)
}

// parseSoak checks the soak time constraint from the gh pr view JSON output.
// Exported for testing.
func parseSoak(data []byte, now time.Time) error {
	var pr prViewResult
	if err := json.Unmarshal(data, &pr); err != nil {
		return fmt.Errorf("parsing pr view: %w", err)
	}

	// Find the most recent commit time.
	var newest time.Time
	for _, c := range pr.Commits {
		if c.CommittedDate.After(newest) {
			newest = c.CommittedDate
		}
	}

	if !newest.IsZero() {
		age := now.Sub(newest)
		if age < MinSoak {
			remaining := MinSoak - age
			return fmt.Errorf("head commit is only %s old (need ≥%s); retry in %s",
				age.Round(time.Second), MinSoak, remaining.Round(time.Second))
		}
	}

	return nil
}

type prHeadResult struct {
	SHA    string
	Branch string
	Repo   string
}

func prHeadInfo(prNum int, repo string) (prHeadResult, error) {
	out, err := prViewJSON(context.Background(), prNum, repo, "headRefName,headRefOid,headRepository,headRepositoryOwner")
	if err != nil {
		return prHeadResult{}, err
	}
	var raw struct {
		HeadRefName    string `json:"headRefName"`
		HeadRepository struct {
			Name string `json:"name"`
		} `json:"headRepository"`
		HeadRepositoryOwner struct {
			Login string `json:"login"`
		} `json:"headRepositoryOwner"`
		HeadRefOid string `json:"headRefOid"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return prHeadResult{}, err
	}
	if raw.HeadRefOid == "" {
		return prHeadResult{}, fmt.Errorf("PR #%d has no headRefOid — cannot anchor merge", prNum)
	}
	return prHeadResult{SHA: raw.HeadRefOid, Branch: raw.HeadRefName, Repo: joinRepo(raw.HeadRepositoryOwner.Login, raw.HeadRepository.Name)}, nil
}
