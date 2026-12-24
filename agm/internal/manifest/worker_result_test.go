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
		done      CompletedWork
		claimed   bool
		wantState WorkerResultState
	}{
		{"no result", nil, CompletedWork{At: at(10), Worked: true}, false, ""},
		{"submitted during this work", &WorkerResult{SubmittedAt: at(5)},
			CompletedWork{At: at(10), IdleAsOf: at(1), Worked: true}, true, WorkerResultCurrent},
		{"submitted before the session was last idle", &WorkerResult{SubmittedAt: at(5)},
			CompletedWork{At: at(20), IdleAsOf: at(12), Worked: true}, false, WorkerResultSuperseded},
		{"later completion without a new submission", &WorkerResult{SubmittedAt: at(5), CompletionAt: at(10)},
			CompletedWork{At: at(20), IdleAsOf: at(12), Worked: true}, false, WorkerResultSuperseded},
		{"exit after the completion it answered", &WorkerResult{SubmittedAt: at(5), CompletionAt: at(10)},
			CompletedWork{At: at(20), IdleAsOf: at(19), Worked: false}, true, WorkerResultCurrent},
		{"exit while idle, never tied to a completion", &WorkerResult{SubmittedAt: at(5)},
			CompletedWork{At: at(20), IdleAsOf: at(19), Worked: false}, false, WorkerResultSubmitted},
		{"replay of the same completion", &WorkerResult{SubmittedAt: at(5), CompletionAt: at(10)},
			CompletedWork{At: at(10), IdleAsOf: at(1), Worked: true}, true, WorkerResultCurrent},
		{"replay after a newer submission", &WorkerResult{SubmittedAt: at(15)},
			CompletedWork{At: at(10), IdleAsOf: at(1), Worked: true}, false, WorkerResultSubmitted},
		{"already superseded", &WorkerResult{SubmittedAt: at(5), CompletionAt: at(10), SupersededAt: at(11)},
			CompletedWork{At: at(20), Worked: false}, false, WorkerResultSuperseded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &Manifest{WorkerResult: tt.result}
			if got := m.ClaimWorkerResult(tt.done); (got != nil) != tt.claimed {
				t.Fatalf("claimed = %v, want %v", got != nil, tt.claimed)
			}
			if tt.result != nil && m.WorkerResult.State() != tt.wantState {
				t.Fatalf("state = %q, want %q", m.WorkerResult.State(), tt.wantState)
			}
		})
	}
}

func TestTransitionStateRetiresResultsOfEarlierWork(t *testing.T) {
	t0 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	submitted := WorkerResult{SubmittedAt: t0}
	answered := WorkerResult{SubmittedAt: t0, CompletionAt: t0.Add(time.Minute)}
	tests := []struct {
		name      string
		result    WorkerResult
		prior     string
		priorAt   time.Time
		state     string
		wantState WorkerResultState
	}{
		{"new work after a completion", answered, StateDone, t0.Add(time.Minute), StateWorking, WorkerResultSuperseded},
		{"new prompt after a completion", answered, StateReady, t0.Add(2 * time.Minute), StateThinking, WorkerResultSuperseded},
		{"session end after a completion", answered, StateDone, t0.Add(time.Minute), StateReady, WorkerResultCurrent},
		{"still in the submitting turn", submitted, StateThinking, t0.Add(-time.Minute), StateThinking, WorkerResultSubmitted},
		{"activity noticed after a quick submission", submitted, StateDone, t0.Add(-time.Minute), StateWorking, WorkerResultSubmitted},
		{"new prompt before the completion was seen", submitted, StateReady, t0.Add(time.Second), StateThinking, WorkerResultSuperseded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := tt.result
			m := &Manifest{WorkerResult: &result, State: tt.prior, StateUpdatedAt: tt.priorAt}
			at := t0.Add(5 * time.Minute)
			m.TransitionState(tt.state, "test", at)
			if got := m.WorkerResult.State(); got != tt.wantState {
				t.Fatalf("result state = %q, want %q", got, tt.wantState)
			}
			if m.State != tt.state || !m.StateUpdatedAt.Equal(at) || m.StateSource != "test" {
				t.Fatalf("state fields = %q %v %q", m.State, m.StateUpdatedAt, m.StateSource)
			}
		})
	}
	(&Manifest{}).TransitionState(StateWorking, "test", t0)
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
