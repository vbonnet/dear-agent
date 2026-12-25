package safegit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

type mergeResult struct {
	State      string `json:"state"`
	HeadRefOid string `json:"headRefOid"`
}

var (
	errMergePending     = errors.New("merge is pending")
	errMergeHeadChanged = errors.New("merge completion head changed")
	// errProviderAuthDenied marks a confirmation failure that repeating cannot
	// fix. An expired, revoked or under-scoped credential answers the same way
	// every time, so polling it to the end of the window only delays the one
	// thing the operator needs to see.
	errProviderAuthDenied = errors.New("provider denied access")
)

// providerAuthDenialMarkers are the shapes gh surfaces on stderr for a
// credential that will not start working within this window. A bare HTTP 403
// is deliberately absent: GitHub also answers rate limiting with 403, and that
// clears on its own, so only an explicit denial phrase counts.
var providerAuthDenialMarkers = []string{
	"http 401",
	"bad credentials",
	"requires authentication",
	"resource not accessible by personal access token",
	"resource not accessible by integration",
	"must have admin rights",
	"insufficient scopes",
	"gh auth login",
}

// providerAuthDenied reports whether err is a non-transient authorization
// failure. Classification is by message because gh reports the HTTP status on
// stderr rather than through an exit code that distinguishes it, and
// runCommandAllowExitCodes folds that stderr into the returned error.
func providerAuthDenied(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, errProviderAuthDenied) {
		return true
	}
	text := strings.ToLower(err.Error())
	if strings.Contains(text, "rate limit") {
		// Primary and secondary rate limits arrive as 403 and recover within
		// the window; treating them as denial abandons an accepted merge.
		return false
	}
	for _, marker := range providerAuthDenialMarkers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// confirmMergedWithin prevents a successful `gh pr merge --auto` invocation from
// being mistaken for a completed merge. GitHub exits zero when auto-merge is
// merely enabled, so cleanup is safe only after the PR reports MERGED at the
// exact head SHA that passed the gates.
func confirmMergedWithin(
	parent context.Context,
	timeout time.Duration,
	prNum int,
	repo, expectedHeadSHA, transport string,
) error {
	confirmCtx, cancel := context.WithTimeout(context.WithoutCancel(parent), timeout)
	defer cancel()

	cmd := exec.CommandContext(confirmCtx, "gh", "pr", "view",
		fmt.Sprintf("%d", prNum), "--repo", repo,
		"--json", "state,headRefOid")
	cmd.WaitDelay = mergeConfirmationCommandWaitDelay
	out, err := runCommand(cmd)
	if err != nil {
		if ctxErr := confirmCtx.Err(); ctxErr != nil {
			err = ctxErr
		}
		return fmt.Errorf("confirming merge completion: %w", err)
	}

	var result mergeResult
	if err := json.Unmarshal(out, &result); err != nil {
		return fmt.Errorf("parsing merge completion state: %w", err)
	}
	return validateMergeResult(result, expectedHeadSHA, transport)
}

func validateMergeResult(result mergeResult, expectedHeadSHA, transport string) error {
	if result.HeadRefOid != expectedHeadSHA {
		return fmt.Errorf("%w: expected %s, got %s", errMergeHeadChanged,
			expectedHeadSHA, result.HeadRefOid)
	}
	if result.State != "MERGED" {
		return fmt.Errorf("%w: %s accepted but PR remains %s; waiting for GitHub to complete it",
			errMergePending, transport,
			strings.ToLower(result.State))
	}
	return nil
}

func waitForMergeCompletion(ctx context.Context, timeout, interval time.Duration, check func() error) error {
	if timeout == 0 {
		timeout = DefaultWatchTimeout
	}
	if interval == 0 {
		interval = 30 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		err := check()
		if err == nil {
			return nil
		}
		if errors.Is(err, errMergeHeadChanged) {
			return err
		}
		if providerAuthDenied(err) {
			// Retrying a denied credential produces the same denial until the
			// window expires, which buries the actionable failure behind 45
			// seconds of identical requests.
			return fmt.Errorf("%w: %w", errProviderAuthDenied, err)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("waiting for merge completion: %w", ctxErr)
		}
		if errors.Is(err, context.Canceled) {
			return err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("merge completion timeout after %s: %w", timeout, err)
		}
		wait := min(interval, remaining)
		select {
		case <-ctx.Done():
			// Provider acceptance can race with caller cancellation between
			// polls. Perform one final bounded exact-head check before the
			// parent cancellation becomes terminal on the next iteration.
			continue
		case <-time.After(wait):
		}
	}
}

// maxMergeDiagnosticBytes bounds how much of the provider command's stderr is
// kept for classification. Denials are short; the tail is where gh prints them.
const maxMergeDiagnosticBytes = 4096

// stderrTail keeps the last maxMergeDiagnosticBytes written to it while
// reporting every byte as written, so the stream it shadows is never cut off.
type stderrTail struct{ buf []byte }

func (t *stderrTail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - maxMergeDiagnosticBytes; over > 0 {
		t.buf = t.buf[over:]
	}
	return len(p), nil
}

func (t *stderrTail) String() string { return string(t.buf) }

// mutationAccessDenial classifies a failed merge command by its diagnostic.
// It returns a terminal error carrying errProviderAuthDenied when the provider
// explicitly refused the credential, and nil otherwise (including for rate
// limits, which recover on their own).
func mutationAccessDenial(runErr error, diagnostic string) error {
	diagnostic = strings.TrimSpace(diagnostic)
	if diagnostic == "" || !providerAuthDenied(errors.New(diagnostic)) {
		return nil
	}
	return fmt.Errorf("%w: %w: %s", errProviderAuthDenied, runErr, diagnostic)
}
