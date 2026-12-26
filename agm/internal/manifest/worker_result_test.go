package manifest

import (
	"testing"
	"time"
)

func TestClaimWorkerResult(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	at := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Minute) }
	tests := []struct {
		name      string
		result    *WorkerResult
		doneAt    time.Time
		newWork   bool
		claimed   bool
		wantState WorkerResultState
	}{
		{"no result", nil, at(10), true, false, ""},
		{"first completion after the submission", &WorkerResult{SubmittedAt: at(5)}, at(10), true, true, WorkerResultCurrent},
		{"exit of an idle session, nothing claimed yet", &WorkerResult{SubmittedAt: at(5)}, at(10), false, true, WorkerResultCurrent},
		{"same completion written again", &WorkerResult{SubmittedAt: at(5), CompletionAt: at(10)}, at(10), true, true, WorkerResultCurrent},
		{"later work without a submission", &WorkerResult{SubmittedAt: at(5), CompletionAt: at(10)}, at(20), true, false, WorkerResultSuperseded},
		{"exit of an idle session after its completion", &WorkerResult{SubmittedAt: at(5), CompletionAt: at(10)}, at(20), false, true, WorkerResultCurrent},
		{"already superseded", &WorkerResult{SubmittedAt: at(5), CompletionAt: at(10), SupersededAt: at(11)}, at(20), false, false, WorkerResultSuperseded},
		{"submitted after this completion", &WorkerResult{SubmittedAt: at(15)}, at(10), true, false, WorkerResultSubmitted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &Manifest{WorkerResult: tt.result}
			if got := m.ClaimWorkerResult(tt.doneAt, tt.newWork); (got != nil) != tt.claimed {
				t.Fatalf("claimed = %v, want %v", got != nil, tt.claimed)
			}
			if tt.result != nil && m.WorkerResult.State() != tt.wantState {
				t.Fatalf("state = %q, want %q", m.WorkerResult.State(), tt.wantState)
			}
		})
	}
}

func TestNewerWorkerResultKeepsLaterSubmissionsAndStamps(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	older := &WorkerResult{Summary: "old", SubmittedAt: t0}
	newer := &WorkerResult{Summary: "new", SubmittedAt: t0.Add(time.Minute)}
	if got := NewerWorkerResult(older, newer); got != newer {
		t.Fatalf("stale writer kept %+v", got)
	}
	if got := NewerWorkerResult(newer, older); got != newer {
		t.Fatalf("new submission lost to %+v", got)
	}
	if got := NewerWorkerResult(nil, older); got != older {
		t.Fatalf("snapshot without a result erased the stored one: %+v", got)
	}
	if got := NewerWorkerResult(older, nil); got != older {
		t.Fatalf("got %+v", got)
	}
	stamped := &WorkerResult{SubmittedAt: t0, CompletionAt: t0.Add(time.Second), SupersededAt: t0.Add(time.Hour)}
	if got := NewerWorkerResult(&WorkerResult{SubmittedAt: t0}, stamped); got.State() != WorkerResultSuperseded || got.CompletionAt.IsZero() {
		t.Fatalf("stale copy dropped the stamps: %+v", got)
	}
}
