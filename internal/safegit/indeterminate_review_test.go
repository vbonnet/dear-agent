package safegit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A canceled caller must not turn an accepted merge into a reported failure.
//
// Cancellation is one of the ways a merge becomes indeterminate: the request
// can be accepted and the caller canceled before the response lands. While the
// probe was skipped whenever ctx was already canceled, confirm() ran with that
// same canceled context, returned on its first read of the normally transient
// OPEN state, and safe-merge reported failure, skipped cleanup, and let watch
// mode retry a merge that had already happened.
func TestCanceledCallerStillProbesIndeterminateMerge(t *testing.T) {
	// Cancellation has to arrive WHILE the provider command is running, which
	// is the race the finding describes. A context already canceled on entry
	// is refused before any mutation starts, which is a different and correct
	// behavior.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	probed := false
	confirmCalls := 0
	failure := runProviderMergeTransaction(
		ctx,
		"",
		[]string{"sleep", "5"}, // killed by the cancellation, exits nonzero
		func() error { confirmCalls++; return errors.New("confirm must not be reached") },
		nil,
		func() error { probed = true; return nil },
	)

	if ctx.Err() == nil {
		t.Fatal("fixture did not cancel while the provider command was running")
	}

	if !probed {
		t.Error("the indeterminate probe was skipped because the caller was canceled")
	}
	if failure != nil {
		t.Errorf("failure = %+v, want the probe's confirmation to stand", failure)
	}
	if confirmCalls != 0 {
		t.Errorf("confirm called %d times, want 0: a successful probe is itself the confirmation", confirmCalls)
	}
}

// An exact-head mismatch found by the rescue probe is terminal and must stay
// terminal. Only an error still carrying errMergeHeadChanged stops watch mode,
// so discarding it in favour of the command error downgrades a safety
// violation into a retryable provider failure.
func TestRescueProbeHeadMismatchIsPreserved(t *testing.T) {
	mismatch := fmt.Errorf("%w: expected abc, got def", errMergeHeadChanged)

	failure := runProviderMergeTransaction(
		context.Background(),
		"",
		[]string{"false"},
		func() error { return errors.New("confirm must not be reached") },
		nil,
		func() error { return mismatch },
	)

	if failure == nil {
		t.Fatal("a head mismatch must fail the transaction")
	}
	if !errors.Is(failure.err, errMergeHeadChanged) {
		t.Errorf("failure.err = %v, want it to keep the errMergeHeadChanged sentinel", failure.err)
	}
	if failure.stage != providerMergeConfirmationStage {
		t.Errorf("failure.stage = %v, want the confirmation stage", failure.stage)
	}
}

// An ordinary probe failure still reports the provider command's own error,
// which is the one that describes what the operator asked for.
func TestUnconfirmedProbeReportsTheCommandError(t *testing.T) {
	failure := runProviderMergeTransaction(
		context.Background(),
		"",
		[]string{"false"},
		func() error { return errors.New("confirm must not be reached") },
		nil,
		func() error { return errMergePending },
	)
	if failure == nil || failure.stage != providerMergeCommandStage {
		t.Fatalf("failure = %+v, want a command-stage failure", failure)
	}
}

// A credential that will not start working must fail immediately rather than
// be retried until the window expires.
func TestWaitForMergeCompletionStopsOnAuthDenial(t *testing.T) {
	for _, denial := range []string{
		"confirming merge completion: exit status 1\nstderr: HTTP 401: Bad credentials",
		"confirming merge completion: exit status 1\nstderr: HTTP 403: Resource not accessible by integration",
		"confirming merge completion: gh auth login required",
	} {
		calls := 0
		start := time.Now()
		err := waitForMergeCompletion(context.Background(), time.Minute, 10*time.Millisecond, func() error {
			calls++
			return errors.New(denial)
		})
		if !errors.Is(err, errProviderAuthDenied) {
			t.Errorf("waitForMergeCompletion(%q) = %v, want an access denial", denial, err)
		}
		if calls != 1 {
			t.Errorf("check called %d times for %q, want 1", calls, denial)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Errorf("polled for %s before reporting a denial", elapsed)
		}
	}
}

// A transient failure is still retried, so the denial classifier did not turn
// every confirmation error into a hard stop.
func TestWaitForMergeCompletionStillRetriesTransientFailures(t *testing.T) {
	calls := 0
	err := waitForMergeCompletion(context.Background(), 5*time.Second, time.Millisecond, func() error {
		calls++
		if calls < 3 {
			return fmt.Errorf("%w: accepted but PR remains open", errMergePending)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("waitForMergeCompletion() = %v, want success after retries", err)
	}
	if calls != 3 {
		t.Errorf("check called %d times, want 3", calls)
	}
}

// An access denial found by the rescue probe is terminal. Returning the
// command error instead hands watch mode a retryable failure, so it would
// repeat the attempt rather than surface the credential problem.
func TestRescueProbeAuthDenialIsPreserved(t *testing.T) {
	denial := fmt.Errorf("%w: HTTP 401: Bad credentials", errProviderAuthDenied)

	failure := runProviderMergeTransaction(
		context.Background(),
		"",
		[]string{"false"},
		func() error { return errors.New("confirm must not be reached") },
		nil,
		func() error { return denial },
	)

	if failure == nil {
		t.Fatal("an access denial must fail the transaction")
	}
	if !errors.Is(failure.err, errProviderAuthDenied) {
		t.Errorf("failure.err = %v, want it to keep the errProviderAuthDenied sentinel", failure.err)
	}
	if failure.stage != providerMergeConfirmationStage {
		t.Errorf("failure.stage = %v, want the confirmation stage", failure.stage)
	}
}

// A zero exit means the provider accepted the merge. If the caller is canceled
// before the out-of-band completion is observed, the ordinary confirmation
// gives up with the cancellation; the detached probe must still get to ask.
func TestCanceledCallerProbesAfterSuccessfulAcceptance(t *testing.T) {
	for _, tc := range []struct {
		name     string
		probe    error
		wantFail bool
		wantErr  error
	}{
		{name: "probe confirms", probe: nil},
		{name: "probe still pending", probe: errMergePending, wantFail: true, wantErr: context.Canceled},
		{name: "probe sees head change", probe: fmt.Errorf("%w: x", errMergeHeadChanged), wantFail: true, wantErr: errMergeHeadChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			probed := false
			failure := runProviderMergeTransaction(
				ctx,
				"",
				[]string{"true"},
				func() error {
					cancel()
					return fmt.Errorf("waiting for merge completion: %w", context.Canceled)
				},
				nil,
				func() error { probed = true; return tc.probe },
			)
			if !probed {
				t.Fatal("the detached probe was not consulted after a canceled confirmation")
			}
			if !tc.wantFail {
				if failure != nil {
					t.Fatalf("failure = %+v, want the probe's confirmation to stand", failure)
				}
				return
			}
			if failure == nil || failure.stage != providerMergeConfirmationStage {
				t.Fatalf("failure = %+v, want a confirmation-stage failure", failure)
			}
			if !errors.Is(failure.err, tc.wantErr) {
				t.Errorf("failure.err = %v, want %v", failure.err, tc.wantErr)
			}
		})
	}
}

// Without cancellation the probe is not a second chance: a confirmation that
// fails on a live caller stands as reported.
func TestSuccessfulAcceptanceWithoutCancellationSkipsProbe(t *testing.T) {
	probed := false
	failure := runProviderMergeTransaction(
		context.Background(),
		"",
		[]string{"true"},
		func() error { return fmt.Errorf("merge completion timeout: %w", errMergePending) },
		nil,
		func() error { probed = true; return nil },
	)
	if probed {
		t.Error("probe ran although the caller was never canceled")
	}
	if failure == nil || !errors.Is(failure.err, errMergePending) {
		t.Fatalf("failure = %+v, want the confirmation error", failure)
	}
}

// GitHub answers rate limiting with HTTP 403. That clears within the window,
// so it must be retried rather than reported as a credential denial.
func TestRateLimited403IsNotAnAuthDenial(t *testing.T) {
	for _, msg := range []string{
		"confirming merge completion: exit status 1\nstderr: HTTP 403: API rate limit exceeded for user ID 1.",
		"confirming merge completion: exit status 1\nstderr: HTTP 403: You have exceeded a secondary rate limit.",
		"confirming merge completion: exit status 1\nstderr: HTTP 403",
	} {
		if providerAuthDenied(errors.New(msg)) {
			t.Errorf("providerAuthDenied(%q) = true, want false", msg)
		}
	}
	calls := 0
	err := waitForMergeCompletion(context.Background(), 5*time.Second, time.Millisecond, func() error {
		calls++
		if calls < 3 {
			return errors.New("stderr: HTTP 403: API rate limit exceeded")
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Fatalf("waitForMergeCompletion() = %v after %d calls, want success after retrying the rate limit", err, calls)
	}
}

// An explicit authorization rejection from the merge command is an answer,
// not a lost response: it must stop before rescue polling, which would only
// watch a still-readable PR stay OPEN, and keep the sentinel watch mode stops on.
func TestMutationAccessDenialSkipsRescueProbe(t *testing.T) {
	probed := false
	failure := runProviderMergeTransaction(
		context.Background(),
		"",
		[]string{"sh", "-c", "echo 'GraphQL: Resource not accessible by integration (mergePullRequest)' >&2; exit 1"},
		func() error { return errors.New("confirm must not be reached") },
		nil,
		func() error { probed = true; return errMergePending },
	)

	if failure == nil {
		t.Fatal("an explicit access denial must fail the transaction")
	}
	if probed {
		t.Error("the rescue probe ran after an explicit access denial")
	}
	if !errors.Is(failure.err, errProviderAuthDenied) {
		t.Errorf("failure.err = %v, want errProviderAuthDenied", failure.err)
	}
}

// A rate-limited mutation is not a denial: it still gets the rescue probe.
func TestRateLimitedMutationStillProbes(t *testing.T) {
	probed := false
	runProviderMergeTransaction(
		context.Background(),
		"",
		[]string{"sh", "-c", "echo 'HTTP 403: API rate limit exceeded' >&2; exit 1"},
		func() error { return nil },
		nil,
		func() error { probed = true; return nil },
	)
	if !probed {
		t.Error("a rate-limited mutation must still be probed for an accepted merge")
	}
}

func TestStderrTailKeepsOnlyTheBoundedTail(t *testing.T) {
	var tail stderrTail
	long := strings.Repeat("x", maxMergeDiagnosticBytes) + "bad credentials"
	if n, err := tail.Write([]byte(long)); err != nil || n != len(long) {
		t.Fatalf("Write = (%d, %v), want every byte reported written", n, err)
	}
	if got := len(tail.String()); got != maxMergeDiagnosticBytes {
		t.Fatalf("kept %d bytes, want %d", got, maxMergeDiagnosticBytes)
	}
	if !strings.HasSuffix(tail.String(), "bad credentials") {
		t.Error("the tail must keep the most recent output")
	}
}

// Teeing stderr makes os/exec drain a pipe. A descendant of the provider
// command that keeps stderr open must not hold the transaction past the
// command's own exit, or neither the probe nor cleanup is ever reached.
func TestMergeCommandDescendantHoldingStderrDoesNotBlock(t *testing.T) {
	start := time.Now()
	runProviderMergeTransaction(
		context.Background(),
		"",
		[]string{"sh", "-c", "sleep 6 >/dev/null & exit 1"},
		func() error { return nil },
		nil,
		func() error { return errMergePending },
	)
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("transaction took %v; a descendant holding stderr must not block it", elapsed)
	}
}
