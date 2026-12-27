package safegit

import (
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
	var marked *mergeNotRequestedError
	if !errors.As(markMergeNotRequested(got), &marked) || errors.Is(marked.err, ErrMergeNotRequested) {
		t.Error("marking twice must not wrap again")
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

// SAFEGIT-43: a confirmation that times out after the merge command ran may
// follow a request GitHub accepted, so its error carries no not-requested
// mark even though it reads "pending"; mergeloop keeps the allowance for it.
func TestPendingConfirmationAfterRequestIsNotMarkedNotRequested(t *testing.T) {
	err := waitForMergeCompletion(t.Context(), time.Millisecond, time.Millisecond, func() error {
		return errMergePending
	})
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "pending") {
		t.Fatalf("pending confirmation error = %v, want one that reads pending", err)
	}
	if errors.Is(err, ErrMergeNotRequested) {
		t.Fatalf("post-request confirmation error marked not requested: %v", err)
	}
}
