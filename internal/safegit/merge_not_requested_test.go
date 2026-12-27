package safegit

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// SAFEGIT-43: every gate passes, then selecting the merge transport fails. That failure
// comes before the provider merge command, so the error must say no merge was
// requested (mergeloop gives the merge allowance back on it) and no merge call
// may reach the provider.
func TestAttemptMergeFailureBeforeMergeRequestIsMarkedNotRequested(t *testing.T) {
	callLog := filepath.Join(t.TempDir(), "calls")
	t.Setenv("FAKE_CALL_LOG", callLog)
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	installRequiredCheckFakeGH(t, `
printf '%s\n' "$*" >> "$FAKE_CALL_LOG"
case "$*" in
  "pr view 7 "*"--json number,"*)
    printf '%s\n' '{"number":7,"state":"OPEN","isDraft":false,"mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","baseRefName":"main","headRefName":"topic","headRefOid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","headRepository":{"name":"repo"},"headRepositoryOwner":{"login":"owner"}}' ;;
  "pr view 7 "*"--json headRefOid,commits"*)
    printf '%s\n' '{"headRefOid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","commits":[{"committedDate":"2000-01-01T00:00:00Z"}]}' ;;
  "pr view 7 "*"--json baseRefName"*) printf '%s\n' '{"baseRefName":"main"}' ;;
  *"rules/branches/main"*) printf '%s\n' '[[]]' ;;
  *"branches/main/protection/required_status_checks"*) printf '%s\n' 'gh: Branch not protected (HTTP 404)' >&2; exit 1 ;;
  "pr checks 7 "*) printf '%s\n' '[]' ;;
  "api repos/owner/repo/pulls/7") printf '%s\n' 'gh: Server Error (HTTP 502)' >&2; exit 1 ;;
  *update-branch*|"pr merge "*|*"/merge"*) printf '%s\n' 'unexpected mutation' >&2; exit 9 ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)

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
	if strings.Contains(string(calls), "pr merge ") || strings.Contains(string(calls), "update-branch") {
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
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stderr capture: %v", err)
	}
	done := make(chan []byte)
	go func() {
		b, _ := io.ReadAll(r)
		done <- b
	}()
	original := os.Stderr
	os.Stderr = w
	func() {
		defer func() { os.Stderr = original }()
		fn()
	}()
	_ = w.Close()
	out := <-done
	_ = r.Close()
	return string(out)
}

func TestSafeMergeBeforeWatching(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	installRequiredCheckFakeGH(t, "exit 99")
	for _, tc := range []struct {
		name string
		want error
	}{
		{"invalid config", os.ErrNotExist},
		{"already canceled", context.Canceled},
		{"watch expired before first attempt", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cfg := MergeConfig{PRNumber: 7, Repo: "owner/repo", Watch: true}
			switch {
			case errors.Is(tc.want, context.Canceled):
				cancel()
			case errors.Is(tc.want, context.DeadlineExceeded):
				cfg.WatchTimeout = time.Nanosecond
			default:
				cfg.ConfigPath = filepath.Join(t.TempDir(), "missing.yml")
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
	t.Chdir(t.TempDir())
	callLog := filepath.Join(t.TempDir(), "calls")
	t.Setenv("FAKE_CALL_LOG", callLog)
	t.Setenv("FAKE_STACK", "null")
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	t.Setenv(indeterminateConfirmWindowEnv, "40ms")
	t.Setenv("LOSE_REPLY", "1")
	installPendingMergeProvider(t)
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

func installPendingMergeProvider(t *testing.T) {
	t.Helper()
	installRequiredCheckFakeGH(t, `
printf '%s\n' "$*" >> "$FAKE_CALL_LOG"
case "$*" in
  "pr view 7 "*"--json number,"*)
    if [ "$LOSE_REPLY" = 1 ] && [ ! -f "$FAKE_CALL_LOG.retry" ]; then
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
  "api repos/owner/repo/pulls/7") printf '{"number":7,"stack":%s}\n' "$FAKE_STACK" ;;
  "api repos/owner/repo/git/ref/heads%2Fmain")
    printf '%s\n' '{"ref":"refs/heads/main","object":{"sha":"cccccccccccccccccccccccccccccccccccccccc","type":"commit"}}' ;;
  "api repos/owner/repo/compare/cccccccccccccccccccccccccccccccccccccccc...aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
    printf '%s\n' '{"status":"ahead","base_commit":{"sha":"cccccccccccccccccccccccccccccccccccccccc"},"merge_base_commit":{"sha":"cccccccccccccccccccccccccccccccccccccccc"}}' ;;
  *update-branch*) printf '%s\n' 'unexpected branch update' >&2; exit 9 ;;
  "pr merge "*|*"/merge"*)
    if [ "${LOSE_REPLY:-}" = 1 ]; then : > "$FAKE_CALL_LOG.sent"; echo "lost reply" >&2; exit 1; fi
    printf '%s\n' '{"merged":false,"message":"queued"}' ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
}

// SAFEGIT-43: once the merge command has run, a confirmation that times out
// may follow a request GitHub accepted, so the error must carry no
// not-requested mark even though it reads "pending", and safe-merge must not
// say it stopped before the request. mergeloop keeps the allowance for it.
// Both merge routes run end to end through attemptMerge: the provider accepts
// the one merge request and the PR then stays OPEN at the gated head.
func TestAttemptMergePendingConfirmationAfterRequestIsNotMarkedNotRequested(t *testing.T) {
	for name, tc := range map[string]struct{ stack, mergeCall string }{
		"ordinary route":     {stack: `null`, mergeCall: "pr merge "},
		"asynchronous route": {stack: `{}`, mergeCall: "/merge"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			callLog := filepath.Join(t.TempDir(), "calls")
			t.Setenv("FAKE_CALL_LOG", callLog)
			t.Setenv("FAKE_STACK", tc.stack)
			t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
			t.Setenv("LOSE_REPLY", "0")
			installPendingMergeProvider(t)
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
