package safegit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// SAFEGIT-43: every gate passes, then selecting the merge transport fails. That failure
// comes before the provider merge command, so the error must say no merge was
// requested (mergeloop goes on to the next PR on it) and no merge call
// may reach the provider.
func TestAttemptMergeFailureBeforeMergeRequestIsMarkedNotRequested(t *testing.T) {
	callLog := installMergeProvider(t, mergeProviderScenario{})

	var err error
	stderr := captureStderr(t, func() {
		err = attemptMerge(t.Context(), MergeConfig{
			PRNumber:        7,
			Repo:            "owner/repo",
			SkipReviewCheck: true,
			Now:             time.Date(2026, 9, 13, 0, 0, 0, 0, time.UTC),
		})
	})
	if !strings.Contains(stderr, "safe-merge: ✗ PR #7 stopped before the merge request: selecting merge transport") {
		t.Errorf("stderr does not name the PR and why it stopped:\n%s", stderr)
	}
	if err == nil || !strings.Contains(err.Error(), "selecting merge transport") {
		t.Fatalf("attemptMerge error = %v, want the merge-transport failure", err)
	}
	if !errors.Is(err, ErrMergeNotRequested) {
		t.Fatalf("pre-request failure not marked ErrMergeNotRequested: %v", err)
	}
	calls, readErr := os.ReadFile(callLog)
	if readErr != nil {
		t.Fatalf("read provider call log: %v", readErr)
	}
	if strings.Contains(string(calls), "pr merge ") || strings.Contains(string(calls), "/merge") || strings.Contains(string(calls), "update-branch") {
		t.Fatalf("pre-request failure still reached a provider mutation:\n%s", calls)
	}
}

func TestMarkMergeNotRequestedKeepsMessageAndChain(t *testing.T) {
	inner := errors.New("soak gate: review bot has not posted")
	got := markMergeNotRequested(inner)
	if got.Error() != inner.Error() {
		t.Errorf("message changed: %q, want %q", got.Error(), inner.Error())
	}
	if !errors.Is(got, inner) || !errors.Is(got, ErrMergeNotRequested) {
		t.Errorf("chain lost: inner=%v marker=%v", errors.Is(got, inner), errors.Is(got, ErrMergeNotRequested))
	}
	again := markMergeNotRequested(got)
	if again.Error() != inner.Error() || !errors.Is(again, inner) || !errors.Is(again, ErrMergeNotRequested) {
		t.Errorf("marking twice changed the error: %q", again.Error())
	}
	if markMergeNotRequested(nil) != nil {
		t.Error("nil must stay nil")
	}
}

// SAFEGIT-43 holds for a dry run too: a dry run never reaches the merge
// command, so a gate failure in one is just as surely not requested.
func TestAttemptMergeDryRunGateFailureIsMarkedNotRequested(t *testing.T) {
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	installRequiredCheckFakeGH(t, `
case "$*" in
  "pr view 7 "*"--json number,"*)
    printf '%s\n' '{"number":7,"state":"MERGED","isDraft":false,"mergeable":"UNKNOWN","mergeStateStatus":"UNKNOWN","baseRefName":"main","headRefName":"topic","headRefOid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","headRepository":{"name":"repo"},"headRepositoryOwner":{"login":"owner"}}' ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
	var err error
	stderr := captureStderr(t, func() {
		err = attemptMerge(t.Context(), MergeConfig{PRNumber: 7, Repo: "owner/repo", DryRun: true})
	})
	if err == nil || !errors.Is(err, ErrMergeNotRequested) {
		t.Fatalf("dry-run gate failure = %v, want ErrMergeNotRequested", err)
	}
	if !strings.Contains(stderr, "stopped before the merge request") {
		t.Errorf("dry-run stderr does not say why it stopped:\n%s", stderr)
	}
}

// captureStderr runs fn with os.Stderr redirected and returns what it wrote.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stderr
	os.Stderr = f
	defer func() {
		os.Stderr = original
		_ = f.Close()
	}()
	fn()
	out, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestInvalidPRDoesNotNameANonexistentRequest(t *testing.T) {
	for _, pr := range []int{0, -1} {
		var err error
		output := captureStderr(t, func() {
			err = SafeMergeContext(t.Context(), MergeConfig{PRNumber: pr, Repo: "owner/repo"})
		})
		if !errors.Is(err, ErrMergeNotRequested) || !strings.Contains(output, "--pr") ||
			strings.Contains(output, "PR #") || strings.Count(output, "\n") != 1 {
			t.Errorf("invalid number %d: got error %v, diagnostic %q", pr, err, output)
		}
	}
}

func TestSafeMergeBeforeWatching(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	installRequiredCheckFakeGH(t, "exit 99")
	for _, tc := range []struct {
		name    string
		config  string
		cancel  bool
		timeout time.Duration
		want    error
	}{
		{name: "invalid config", config: filepath.Join(t.TempDir(), "missing.yml"), want: os.ErrNotExist},
		{name: "already canceled", cancel: true, want: context.Canceled},
		{name: "watch expired before first attempt", timeout: -time.Second, want: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cfg := MergeConfig{PRNumber: 7, Repo: "owner/repo", Watch: true, ConfigPath: tc.config, WatchTimeout: tc.timeout}
			if tc.cancel {
				cancel()
			}
			var err error
			output := captureStderr(t, func() { err = SafeMergeContext(ctx, cfg) })
			if !errors.Is(err, tc.want) || !errors.Is(err, ErrMergeNotRequested) {
				t.Errorf("wanted a pre-request failure preserving %v, got %v", tc.want, err)
			}
			if err == nil || strings.Count(output, "PR #7 stopped before the merge request") != 1 || !strings.Contains(output, err.Error()) {
				t.Errorf("wanted one PR diagnostic naming the failure, got %q", output)
			}
		})
	}
}

func TestWatchCannotRefundAfterLostMergeReply(t *testing.T) {
	callLog := installMergeProvider(t, mergeProviderScenario{stack: "null", retryGate: true, loseReply: true})
	t.Setenv(indeterminateConfirmWindowEnv, "40ms")
	var err error
	output := captureStderr(t, func() {
		err = SafeMergeContext(t.Context(), MergeConfig{
			PRNumber: 7, Repo: "owner/repo", Watch: true, SkipReviewCheck: true,
			WatchTimeout: 4 * time.Second, WatchInterval: 100 * time.Millisecond,
			Now: time.Date(2026, 9, 13, 0, 0, 0, 0, time.UTC),
		})
	})
	calls, readErr := os.ReadFile(callLog)
	if readErr != nil || strings.Count(string(calls), "pr merge ") != 1 || !strings.Contains(string(calls), "--json state,headRefOid") {
		t.Fatalf("expected one merge request and a confirmation read: %v, %s", readErr, calls)
	}
	if err == nil || errors.Is(err, ErrMergeNotRequested) {
		t.Fatalf("watch marked a sent request as never issued: %v", err)
	}
	if !strings.Contains(output, "temporary gate outage") || !strings.Contains(err.Error(), "gh pr merge failed") {
		t.Errorf("expected the initial gate to retry and preserve the provider failure, got %v and %s", err, output)
	}
}

func TestWatchTimeoutAfterGateFailureKeepsReasonAndMark(t *testing.T) {
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		gate := errors.New("waiting for checks")
		cfg := MergeConfig{PRNumber: 7, Repo: "owner/repo", WatchTimeout: time.Minute, WatchInterval: time.Hour}
		attempts := 0
		err := watchMergeWithAttempt(t.Context(), cfg, func(context.Context, MergeConfig) error {
			attempts++
			return markMergeNotRequested(gate)
		})
		if attempts != 1 || !errors.Is(err, gate) || !errors.Is(err, ErrMergeNotRequested) {
			t.Fatalf("want the one pre-request gate failure after timing out, got %d attempts and %v", attempts, err)
		}
	})
}

func TestWatchKeepsGateFailureWhenCanceledBetweenAttempts(t *testing.T) {
	installMergeProvider(t, mergeProviderScenario{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cfg := MergeConfig{PRNumber: 7, Repo: "owner/repo", SkipReviewCheck: true, Watch: true}
	var err error
	output := captureStderr(t, func() {
		err = watchMergeWithAttempt(ctx, cfg, func(ctx context.Context, cfg MergeConfig) error {
			failure := attemptMerge(ctx, cfg)
			cancel()
			return failure
		})
	})
	if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrMergeNotRequested) {
		t.Fatalf("wanted cancellation before any request, got %v", err)
	}
	if strings.Count(output, "PR #7 stopped before the merge request") != 1 || !strings.Contains(output, "selecting merge transport") {
		t.Fatalf("expected the one gate failure to be reported once: %q", output)
	}
}

func TestCancellationDuringMergePreparation(t *testing.T) {
	calls := installMergeProvider(t, mergeProviderScenario{stack: "null"})
	dir := t.TempDir()
	marker := filepath.Join(dir, "preparing")
	t.Setenv("PREPARE_MARKER", marker)
	// Hold Git's local worktree inventory open until cancellation. No
	// provider mutation should have happened at that point.
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(`#!/bin/sh
if [ "$1" = worktree ] && [ "$2" = list ]; then
  : > "$PREPARE_MARKER"
  exec sleep 30
fi
exit 1
`), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := os.Stat(marker); err == nil {
					cancel()
					return
				}
			}
		}
	}()
	var err error
	output := captureStderr(t, func() {
		err = SafeMergeContext(ctx, MergeConfig{PRNumber: 7, Repo: "owner/repo", SkipReviewCheck: true})
	})
	cancel()
	<-stopped
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatalf("never reached local preparation: %v, %v", statErr, err)
	}
	log, readErr := os.ReadFile(calls)
	if readErr != nil || strings.Contains(string(log), "pr merge ") || strings.Contains(string(log), "/merge") {
		t.Fatalf("expected no merge request: %v, %s", readErr, log)
	}
	if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrMergeNotRequested) {
		t.Errorf("expected cancellation before request, got %v", err)
	}
	if strings.Count(output, "PR #7 stopped before the merge request") != 1 {
		t.Errorf("missing pre-request diagnostic: %s", output)
	}
}

func TestWatchCancellationAfterRequestIsNotMarked(t *testing.T) {
	callLog := installMergeProvider(t, mergeProviderScenario{stack: "null"})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cfg := MergeConfig{PRNumber: 7, Repo: "owner/repo", SkipReviewCheck: true, Watch: true}
	var err error
	output := captureStderr(t, func() {
		err = watchMergeWithAttempt(ctx, cfg, func(ctx context.Context, cfg MergeConfig) error {
			// Cancel the outer watch as it receives an unconfirmed request.
			cfg.WatchTimeout = 50 * time.Millisecond
			cfg.WatchInterval = 5 * time.Millisecond
			pending := attemptMerge(ctx, cfg)
			if !errors.Is(pending, errMergePending) {
				t.Errorf("expected pending confirmation, got %v", pending)
			}
			cancel()
			return pending
		})
	})
	calls, readErr := os.ReadFile(callLog)
	if readErr != nil || strings.Count(string(calls), "pr merge ") != 1 {
		t.Fatalf("expected a single merge request: %v, %s", readErr, calls)
	}
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrMergeNotRequested) || strings.Contains(output, "stopped before the merge request") {
		t.Fatalf("expected cancellation after a request, got %v and %s", err, output)
	}
}

type mergeProviderScenario struct {
	stack     string // An empty response simulates a failed transport lookup.
	retryGate bool
	loseReply bool
}

func installMergeProvider(t *testing.T, scenario mergeProviderScenario) string {
	t.Helper()
	t.Chdir(t.TempDir())
	callLog := filepath.Join(t.TempDir(), "calls")
	t.Setenv("FAKE_CALL_LOG", callLog)
	t.Setenv("FAKE_STACK", scenario.stack)
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	t.Setenv("LOSE_REPLY", strconv.FormatBool(scenario.loseReply))
	t.Setenv("RETRY_GATE", strconv.FormatBool(scenario.retryGate))
	installRequiredCheckFakeGH(t, `
printf '%s\n' "$*" >> "$FAKE_CALL_LOG"
case "$*" in
  "pr view 7 "*"--json number,"*)
    if [ "$RETRY_GATE" = true ] && [ ! -f "$FAKE_CALL_LOG.retry" ]; then
      : > "$FAKE_CALL_LOG.retry"; echo "temporary gate outage" >&2; exit 1
    fi
    if [ -f "$FAKE_CALL_LOG.sent" ]; then echo "later gate unavailable" >&2; exit 1; fi
    printf '%s\n' '{"number":7,"state":"OPEN","isDraft":false,"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","baseRefName":"main","headRefName":"topic","headRefOid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","headRepository":{"name":"repo"},"headRepositoryOwner":{"login":"owner"}}' ;;
  "pr view 7 "*"--json headRefOid,commits"*)
    printf '%s\n' '{"headRefOid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","commits":[{"committedDate":"2000-01-01T00:00:00Z"}]}' ;;
  "pr view 7 "*"--json baseRefName,headRefOid"*)
    printf '%s\n' '{"baseRefName":"main","headRefOid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}' ;;
  "pr view 7 "*"--json baseRefName"*) printf '%s\n' '{"baseRefName":"main"}' ;;
  "pr view 7 "*"--json mergeStateStatus"*) printf '%s\n' '{"mergeStateStatus":"CLEAN"}' ;;
  "pr view 7 "*"--json state,headRefOid"*)
    printf '%s\n' '{"state":"OPEN","headRefOid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}' ;;
  *"rules/branches/main"*) printf '%s\n' '[[]]' ;;
  *"branches/main/protection/required_status_checks"*) printf '%s\n' 'gh: Branch not protected (HTTP 404)' >&2; exit 1 ;;
  "pr checks 7 "*) printf '%s\n' '[]' ;;
  "api repos/owner/repo/pulls/7")
    if [ -z "$FAKE_STACK" ]; then echo "gh: Server Error (HTTP 502)" >&2; exit 1; fi
    printf '{"number":7,"stack":%s}\n' "$FAKE_STACK" ;;
  "api repos/owner/repo/stacks/43")
    printf '%s\n' '{"number":43,"pull_requests":[{"number":7,"state":"open","head":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}]}' ;;
  "api repos/owner/repo/git/ref/heads%2Fmain")
    printf '%s\n' '{"ref":"refs/heads/main","object":{"sha":"cccccccccccccccccccccccccccccccccccccccc","type":"commit"}}' ;;
  "api repos/owner/repo/compare/cccccccccccccccccccccccccccccccccccccccc...aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
    printf '%s\n' '{"status":"ahead","base_commit":{"sha":"cccccccccccccccccccccccccccccccccccccccc"},"merge_base_commit":{"sha":"cccccccccccccccccccccccccccccccccccccccc"}}' ;;
  *update-branch*) printf '%s\n' 'unexpected branch update' >&2; exit 9 ;;
  "pr merge "*|*"/merge"*)
    if [ "$LOSE_REPLY" = true ]; then : > "$FAKE_CALL_LOG.sent"; echo "lost reply" >&2; exit 1; fi
    printf '%s\n' '{"merged":false,"message":"queued"}' ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
	return callLog
}

// SAFEGIT-43: once the merge command has run, a confirmation that times out
// may follow a request GitHub accepted, so the error must carry no
// not-requested mark even though it reads "pending", and safe-merge must not
// say it stopped before the request. mergeloop merges nothing else in that tick.
// Both merge routes run end to end through attemptMerge: the provider accepts
// the one merge request and the PR then stays OPEN at the gated head.
func TestAttemptMergePendingConfirmationAfterRequestIsNotMarkedNotRequested(t *testing.T) {
	for _, tc := range []struct{ name, stack, mergeCall string }{
		{"ordinary route", "null", "pr merge "},
		{"asynchronous route", `{"number":43}`, "/merge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callLog := installMergeProvider(t, mergeProviderScenario{stack: tc.stack})
			var err error
			stderr := captureStderr(t, func() {
				err = attemptMerge(t.Context(), MergeConfig{
					PRNumber:        7,
					Repo:            "owner/repo",
					SkipReviewCheck: true,
					WatchTimeout:    50 * time.Millisecond,
					WatchInterval:   5 * time.Millisecond,
					Now:             time.Date(2026, 9, 13, 0, 0, 0, 0, time.UTC),
				})
			})
			calls, readErr := os.ReadFile(callLog)
			if readErr != nil {
				t.Fatalf("read provider call log: %v", readErr)
			}
			if n := strings.Count(string(calls), tc.mergeCall); n != 1 {
				t.Fatalf("merge requests = %d, want exactly 1:\n%s", n, calls)
			}
			if err == nil || !errors.Is(err, errMergePending) {
				t.Fatalf("attemptMerge error = %v, want a pending confirmation", err)
			}
			if errors.Is(err, ErrMergeNotRequested) {
				t.Fatalf("post-request confirmation error marked not requested: %v", err)
			}
			if strings.Contains(stderr, "stopped before the merge request") {
				t.Errorf("stderr says the merge was never requested:\n%s", stderr)
			}
		})
	}
}

// SAFEGIT-57: a push between the caller's checks and the merge brings in code
// the caller never saw. The head it did check still reaches the merge command.
func TestSafeMergeMergesOnlyTheHeadTheCallerChecked(t *testing.T) {
	const currentHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	moved := strings.Repeat("e", 40)
	merge := func(t *testing.T, expected, target string) (string, error) {
		callLog := installMergeProvider(t, mergeProviderScenario{stack: "null"})
		var err error
		_ = captureStderr(t, func() {
			err = SafeMerge(MergeConfig{
				PRNumber:        7,
				Repo:            "owner/repo",
				SkipReviewCheck: true,
				ExpectedHead:    expected,
				ExpectedBase:    target,
				WatchTimeout:    50 * time.Millisecond,
				WatchInterval:   5 * time.Millisecond,
				Now:             time.Date(2026, 9, 13, 0, 0, 0, 0, time.UTC),
			})
		})
		calls, readErr := os.ReadFile(callLog)
		if readErr != nil {
			t.Fatalf("read provider call log: %v", readErr)
		}
		return string(calls), err
	}

	t.Run("the head moved", func(t *testing.T) {
		calls, err := merge(t, moved, "main")
		if !errors.Is(err, ErrMergeNotRequested) || !strings.Contains(err.Error(), "head moved from "+moved) {
			t.Errorf("SafeMerge error = %v, want a refusal that names the moved head", err)
		}
		if strings.Contains(calls, "pr merge ") {
			t.Errorf("a moved head still reached the merge command:\n%s", calls)
		}
	})
	t.Run("the target changed without a push", func(t *testing.T) {
		calls, err := merge(t, currentHead, "release")
		if !errors.Is(err, ErrMergeNotRequested) || strings.Contains(calls, "pr merge ") {
			t.Fatalf("retargeted request should stop before merge: %v, calls %s", err, calls)
		}
	})
	t.Run("the head is the one checked", func(t *testing.T) {
		calls, err := merge(t, currentHead, "main")
		if errors.Is(err, ErrMergeNotRequested) {
			t.Errorf("SafeMerge refused the head the caller checked: %v", err)
		}
		if n := strings.Count(calls, "pr merge "); n != 1 {
			t.Errorf("merge requests = %d, want 1:\n%s", n, calls)
		}
	})
}
