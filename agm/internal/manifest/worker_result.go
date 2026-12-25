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
	// CompletionAt is the completion this result came with, zero until AGM has
	// recorded one.
	CompletionAt time.Time `yaml:"completion_at,omitempty" json:"completion_at,omitzero"`
	// SupersededAt is the first later completion that came without a result of
	// its own.
	SupersededAt time.Time `yaml:"superseded_at,omitempty" json:"superseded_at,omitzero"`
}

// WorkerResultState relates a stored result to the completions AGM recorded. It
// says nothing about work in progress: a session given a follow-up task keeps
// its last result current until that task finishes.
type WorkerResultState string

// Worker result states.
const (
	// WorkerResultSubmitted means AGM has recorded no completion since the
	// submission.
	WorkerResultSubmitted WorkerResultState = "submitted"
	// WorkerResultCurrent means it came with the last completion AGM recorded.
	WorkerResultCurrent WorkerResultState = "current"
	// WorkerResultSuperseded means the session finished something later without
	// submitting a result.
	WorkerResultSuperseded WorkerResultState = "superseded"
)

// State reports how the result relates to the completions AGM recorded.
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

// ClaimWorkerResult ties the session's result to a completion and returns it, or
// nil when it belongs to an earlier one. The first completion after a
// submission claims the result; a later one supersedes it if it finished
// something new, which an idle session's exit does not.
func (m *Manifest) ClaimWorkerResult(at time.Time, newWork bool) *WorkerResult {
	r := m.WorkerResult
	if r == nil || !r.SupersededAt.IsZero() || r.SubmittedAt.After(at) {
		return nil
	}
	if r.CompletionAt.IsZero() {
		r.CompletionAt = at
	} else if newWork && !r.CompletionAt.Equal(at) { // equal: the same completion, written again
		r.SupersededAt = at
		return nil
	}
	return r
}
