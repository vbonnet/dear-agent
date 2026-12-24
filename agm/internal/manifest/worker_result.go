package manifest

import "time"

// WorkerResultSchemaVersion identifies the stored and wire shape of WorkerResult.
const WorkerResultSchemaVersion = 1

// WorkerResultStatus is the worker's own verdict on its task. The values match
// the terminal vocabulary of the VROOM completion contract.
type WorkerResultStatus string

// Worker result statuses.
const (
	WorkerResultDone             WorkerResultStatus = "done"
	WorkerResultDoneWithConcerns WorkerResultStatus = "done_with_concerns"
	WorkerResultFailed           WorkerResultStatus = "failed"
)

// Evidence outcomes.
const (
	EvidencePassed  = "passed"
	EvidenceFailed  = "failed"
	EvidenceSkipped = "skipped"
)

// WorkerEvidence is one check the worker ran and what came of it.
type WorkerEvidence struct {
	Check   string `yaml:"check" json:"check"`
	Command string `yaml:"command,omitempty" json:"command,omitempty"`
	Outcome string `yaml:"outcome" json:"outcome"`
}

// WorkerResult is what a worker hands in when it finishes the task its session
// was given. It is the typed counterpart of FinalOutput, which stays the
// fallback for workers that submit nothing.
type WorkerResult struct {
	SchemaVersion int                `yaml:"schema_version" json:"schema_version"`
	Status        WorkerResultStatus `yaml:"status" json:"status"`
	Summary       string             `yaml:"summary" json:"summary"`
	PullRequests  []string           `yaml:"pull_requests,omitempty" json:"pull_requests,omitempty"`
	Evidence      []WorkerEvidence   `yaml:"evidence,omitempty" json:"evidence,omitempty"`
	Concerns      string             `yaml:"concerns,omitempty" json:"concerns,omitempty"`
	Blocker       string             `yaml:"blocker,omitempty" json:"blocker,omitempty"`
	SubmittedAt   time.Time          `yaml:"submitted_at" json:"submitted_at"`
	// CompletionAt is when AGM saw the session finish the work this result
	// answers. Zero until the completion watcher has seen that.
	CompletionAt time.Time `yaml:"completion_at,omitempty" json:"completion_at,omitzero"`
	// SupersededAt is when the session was seen on later work, from which point
	// the result only describes an earlier task.
	SupersededAt time.Time `yaml:"superseded_at,omitempty" json:"superseded_at,omitzero"`
}

// WorkerResultState says which task a stored result speaks for.
type WorkerResultState string

// Worker result states.
const (
	// WorkerResultSubmitted means the session has not been seen to finish since
	// the submission.
	WorkerResultSubmitted WorkerResultState = "submitted"
	// WorkerResultCurrent means it answers the session's latest finished work.
	WorkerResultCurrent WorkerResultState = "current"
	// WorkerResultSuperseded means the session has worked on something since.
	WorkerResultSuperseded WorkerResultState = "superseded"
)

// State reports which task the result speaks for.
func (r *WorkerResult) State() WorkerResultState {
	switch {
	case !r.SupersededAt.IsZero():
		return WorkerResultSuperseded
	case r.CompletionAt.IsZero():
		return WorkerResultSubmitted
	default:
		return WorkerResultCurrent
	}
}

// Clone returns an independent copy, or nil.
func (r *WorkerResult) Clone() *WorkerResult {
	if r == nil {
		return nil
	}
	c := *r
	c.PullRequests = append([]string(nil), r.PullRequests...)
	c.Evidence = append([]WorkerEvidence(nil), r.Evidence...)
	return &c
}

// NewerWorkerResult picks between two copies of a session's result so that a
// writer holding an old snapshot cannot undo a later submission or drop a
// stamp another writer already made on the same one.
func NewerWorkerResult(ours, stored *WorkerResult) *WorkerResult {
	if stored == nil {
		return ours
	}
	if ours == nil || stored.SubmittedAt.After(ours.SubmittedAt) {
		return stored
	}
	if stored.SubmittedAt.Equal(ours.SubmittedAt) {
		if ours.CompletionAt.IsZero() {
			ours.CompletionAt = stored.CompletionAt
		}
		if ours.SupersededAt.IsZero() {
			ours.SupersededAt = stored.SupersededAt
		}
	}
	return ours
}

// TransitionState records a new readiness state and retires a worker result
// that the new state proves to be about earlier work. A result just submitted
// survives a busy state on its own, since the worker may still be in the turn
// that submitted it; it is retired once that turn is known to have ended.
func (m *Manifest) TransitionState(state, source string, at time.Time) {
	if r := m.WorkerResult; r != nil && startsWork(state) {
		turnEnded := (m.State == StateReady || m.State == StateDone) && !m.StateUpdatedAt.Before(r.SubmittedAt)
		if r.State() == WorkerResultCurrent || (r.State() == WorkerResultSubmitted && turnEnded) {
			r.SupersededAt = at
		}
	}
	m.State = state
	m.StateUpdatedAt = at
	m.StateSource = source
}

func startsWork(state string) bool {
	return state == StateWorking || state == StateThinking
}

// CompletedWork describes one observed completion for ClaimWorkerResult.
type CompletedWork struct {
	At time.Time
	// IdleAsOf is the last moment the session was known to be idle before this
	// stretch of work.
	IdleAsOf time.Time
	// Worked is false for a session that merely exited while idle.
	Worked bool
}

// ClaimWorkerResult ties the session's result to a completion and returns it
// when it answers that completion, nil when it does not. A result submitted
// before the session was last idle belongs to earlier work and is never
// returned for this one.
func (m *Manifest) ClaimWorkerResult(done CompletedWork) *WorkerResult {
	r := m.WorkerResult
	if r == nil || r.State() == WorkerResultSuperseded || r.SubmittedAt.After(done.At) {
		return nil
	}
	if r.State() == WorkerResultCurrent {
		// Same completion replayed, or an exit after the completion it answered.
		if !done.Worked || r.CompletionAt.Equal(done.At) {
			return r
		}
		r.SupersededAt = done.At
		return nil
	}
	if r.SubmittedAt.Before(done.IdleAsOf) {
		if done.Worked {
			r.SupersededAt = done.At
		}
		return nil
	}
	r.CompletionAt = done.At
	return r
}
