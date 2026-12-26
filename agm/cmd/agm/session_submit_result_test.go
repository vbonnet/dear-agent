package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/ops"
)

func TestDecodeSubmitResult(t *testing.T) {
	req, err := decodeSubmitResult(strings.NewReader(`{
		"status": "failed", "summary": "Not done.", "blocker": "CI is down",
		"evidence": [{"check": "unit tests", "command": "go test ./...", "outcome": "failed"}]
	}`), "worker-a")
	if err != nil {
		t.Fatalf("decodeSubmitResult: %v", err)
	}
	if req.CallerSession != "worker-a" || req.Status != "failed" || req.Blocker != "CI is down" ||
		len(req.Evidence) != 1 || req.Evidence[0].Command != "go test ./..." {
		t.Fatalf("request = %+v", req)
	}

	for _, input := range []string{`{"status":"done","notes":"no such field"}`, `done`, ``} {
		_, err := decodeSubmitResult(strings.NewReader(input), "worker-a")
		var opErr *ops.OpError
		if !errors.As(err, &opErr) || opErr.Code != ops.ErrCodeInvalidInput {
			t.Fatalf("%q error = %v, want invalid input", input, err)
		}
	}
}

func TestCompletionBodyPrefersTheSubmittedResult(t *testing.T) {
	event := ops.CompletionEvent{SessionName: "worker-a", Harness: "claude-code", TransitionType: "idle", Output: "terminal tail"}
	if got, want := completionBody(event), "Session \"worker-a\" (claude-code) finished working and is idle.\nterminal tail"; got != want {
		t.Fatalf("body without a result = %q, want %q", got, want)
	}

	event.Result = &manifest.WorkerResult{
		Status:       manifest.WorkerResultDoneWithConcerns,
		Summary:      "Bounded the retry loop.",
		Concerns:     "The limit is a guess.",
		SubmittedAt:  time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC),
		PullRequests: []string{"https://github.com/owner/repo/pull/12"},
		Evidence: []manifest.WorkerEvidence{
			{Check: "unit tests", Outcome: "passed"}, {Check: "e2e", Outcome: "skipped"}, {Check: "lint", Outcome: "passed"},
		},
	}
	want := `Session "worker-a" (claude-code) finished working and is idle.
Result: done_with_concerns (submitted 2026-12-24T10:00:00Z)
Summary: Bounded the retry loop.
Concerns: The limit is a guess.
Pull requests: https://github.com/owner/repo/pull/12
Checks skipped: e2e
Checks passed: unit tests, lint`
	if got := completionBody(event); got != want {
		t.Fatalf("body with a result:\n%s\nwant:\n%s", got, want)
	}

	event.Result.PullRequests = slices.Repeat([]string{"https://github.com/owner/repo/pull/" + strings.Repeat("9", 400)}, 20)
	got := completionBody(event)
	if len(got) > maxRelayedResult+200 || !strings.Contains(got, "The limit is a guess.") || !strings.HasSuffix(got, "(cut)") {
		t.Fatalf("an oversized result was relayed as %d bytes ending %q", len(got), got[len(got)-20:])
	}
}
