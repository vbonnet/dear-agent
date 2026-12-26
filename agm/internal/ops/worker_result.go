package ops

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	inttmux "github.com/vbonnet/dear-agent/agm/internal/tmux"
)

// Size limits keep a result small enough to relay whole into another session.
const (
	maxResultSummary  = 2000
	maxResultNote     = 1000
	maxResultCommand  = 500
	maxResultCheck    = 200
	maxResultPRs      = 20
	maxResultEvidence = 30
)

// SubmitWorkerResultRequest is the result a worker hands in for its own session.
type SubmitWorkerResultRequest struct {
	// CallerSession is the session the calling process runs in, from the
	// function of that name. Surfaces fill it in; it is not part of the input.
	CallerSession string `json:"-"`
	// SessionID names the caller's own session when CallerSession is empty.
	SessionID    string                    `json:"session_id,omitempty"`
	Status       string                    `json:"status"`
	Summary      string                    `json:"summary"`
	PullRequests []string                  `json:"pull_requests,omitempty"`
	Evidence     []manifest.WorkerEvidence `json:"evidence,omitempty"`
	Concerns     string                    `json:"concerns,omitempty"`
	Blocker      string                    `json:"blocker,omitempty"`
}

// SubmitWorkerResultResult confirms what was recorded.
type SubmitWorkerResultResult struct {
	Operation   string `json:"operation"`
	SessionID   string `json:"session_id"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	SubmittedAt string `json:"submitted_at"`
}

// recordResultAttempts bounds how often a submission is written again after a
// concurrent whole-record writer erased it.
const recordResultAttempts = 3

// CallerSession names the session this process runs in. It asks AGM's tmux
// server first, because AGM_SESSION_NAME is fixed at launch and still holds the
// old name after a rename. Outside a pane of that server tmux would answer for
// some other session, so only the variable counts there. When AGM's server does
// not answer, the variable is no substitute: another session may have taken the
// old name since.
func CallerSession() (string, error) {
	socket, _, _ := strings.Cut(os.Getenv("TMUX"), ",")
	if os.Getenv("TMUX_PANE") == "" || socket != inttmux.GetSocketPath() {
		return os.Getenv("AGM_SESSION_NAME"), nil
	}
	name, err := inttmux.GetCurrentSessionName()
	if err == nil && name == "" {
		err = errors.New("tmux returned an empty session name")
	}
	if err != nil {
		return "", errCallerLookup(err)
	}
	return name, nil
}

// errCallerLookup is for a caller that runs in a pane of AGM's tmux server
// while that server does not say which one.
func errCallerLookup(cause error) *OpError {
	e := ErrTmuxNotRunning()
	e.Title = "Tmux did not say which session is calling"
	e.Detail = fmt.Sprintf("AGM's tmux server did not answer: %v. Nothing was recorded, because AGM_SESSION_NAME can hold a name that another session has taken since.", cause)
	e.Suggestions = []string{
		"Submit the same result again; nothing in it needs to change.",
		fmt.Sprintf("Check that the AGM tmux socket is reachable: `tmux -S %s list-sessions`.", inttmux.GetSocketPath()),
	}
	e.cause = cause
	return e
}

// SubmitWorkerResult validates a worker's result and records it on the
// worker's own session, replacing any result submitted before.
func SubmitWorkerResult(ctx *OpContext, req *SubmitWorkerResultRequest) (*SubmitWorkerResultResult, error) {
	if req == nil {
		return nil, ErrInvalidInput("status", "A result is required.")
	}
	result, err := newWorkerResult(req)
	if err != nil {
		return nil, err
	}
	m, err := resolveSubmittingSession(ctx, req)
	if err != nil {
		return nil, err
	}
	out := &SubmitWorkerResultResult{
		Operation: "submit_result", SessionID: m.SessionID, Name: m.Name,
		Status: string(result.Status), SubmittedAt: result.SubmittedAt.Format(time.RFC3339),
	}
	store, ok := ctx.Storage.(dolt.WorkerResultStore)
	if !ok {
		return nil, ErrStorageError("submit_result", errors.New("session storage cannot record worker results"))
	}
	for range recordResultAttempts {
		if err := store.RecordWorkerResult(requestContext(ctx), m.SessionID, result); err != nil {
			return nil, ErrStorageError("submit_result", err)
		}
		// Read back: a writer that loaded the record before this submission can
		// still save its older copy over it, and a lost result looks to everyone
		// else like a worker that never answered.
		stored, err := ctx.Storage.GetSession(m.SessionID)
		if err != nil {
			return nil, ErrStorageError("submit_result", err)
		}
		if stored != nil && stored.WorkerResult != nil && !stored.WorkerResult.SubmittedAt.Before(result.SubmittedAt) {
			return out, nil
		}
	}
	return nil, ErrStorageError("submit_result", errors.New("the result kept being overwritten by another writer; submit it again"))
}

// resolveSubmittingSession finds the caller's own session. A name in the
// request that points anywhere else is refused, so a worker cannot replace
// another session's result by mistake.
func resolveSubmittingSession(ctx *OpContext, req *SubmitWorkerResultRequest) (*manifest.Manifest, error) {
	caller, named := strings.TrimSpace(req.CallerSession), strings.TrimSpace(req.SessionID)
	if caller == "" && named == "" {
		return nil, ErrInvalidInput("session_id",
			"AGM cannot tell which session is calling: this is not one of its tmux panes and AGM_SESSION_NAME is not set. Put your own session's name or ID in session_id.")
	}
	active, err := ctx.Storage.ListSessions(&dolt.SessionFilter{ExcludeArchived: true})
	if err != nil {
		return nil, ErrStorageError("submit_result", err)
	}
	own, err := matchSubmittingSession(caller, active)
	if err != nil {
		return nil, err
	}
	target, err := matchSubmittingSession(named, active)
	if err != nil {
		return nil, err
	}
	switch {
	case caller != "" && own == nil:
		// A name in the request doesn't make up for this: it could be anyone's.
		return nil, ErrSessionNotFound(caller)
	case own == nil && target == nil:
		return nil, ErrSessionNotFound(named)
	case own == nil:
		return target, nil
	case named != "" && (target == nil || target.SessionID != own.SessionID):
		return nil, ErrInvalidInput("session_id",
			fmt.Sprintf("session_id %q is not the session you are running in (%s). Leave session_id out to submit your own result.", named, own.Name))
	}
	return own, nil
}

func matchSubmittingSession(name string, active []*manifest.Manifest) (*manifest.Manifest, error) {
	m, err := matchSessionTarget(name, active)
	if err != nil {
		return nil, ErrInvalidInput("session_id", err.Error()+". Use the session's full ID.")
	}
	return m, nil
}

// newWorkerResult checks a submission. Every refusal says how to correct it,
// because the caller is an agent that will try again.
func newWorkerResult(req *SubmitWorkerResultRequest) (*manifest.WorkerResult, error) {
	r := &manifest.WorkerResult{
		SchemaVersion: manifest.WorkerResultSchemaVersion,
		Status:        manifest.WorkerResultStatus(strings.TrimSpace(req.Status)),
		Summary:       strings.TrimSpace(req.Summary),
		PullRequests:  req.PullRequests,
		Evidence:      req.Evidence,
		Concerns:      strings.TrimSpace(req.Concerns),
		Blocker:       strings.TrimSpace(req.Blocker),
		SubmittedAt:   time.Now().UTC(),
	}
	switch r.Status {
	case manifest.WorkerResultDone:
		if r.Concerns != "" || r.Blocker != "" {
			return nil, ErrInvalidInput("status", "status done takes no concerns or blocker. Use done_with_concerns or failed, or leave them out.")
		}
	case manifest.WorkerResultDoneWithConcerns:
		if r.Concerns == "" {
			return nil, ErrInvalidInput("concerns", "status done_with_concerns needs concerns: say what the reviewer should look at.")
		}
	case manifest.WorkerResultFailed:
		if r.Blocker == "" {
			return nil, ErrInvalidInput("blocker", "status failed needs blocker: say what stopped the work and what would unblock it.")
		}
	default:
		return nil, ErrInvalidInput("status", fmt.Sprintf("status %q is not one of done, done_with_concerns, failed.", req.Status))
	}
	if r.Summary == "" {
		return nil, ErrInvalidInput("summary", "summary is required: say in a few sentences what changed.")
	}
	for _, f := range []struct {
		name, value string
		limit       int
	}{
		{"summary", r.Summary, maxResultSummary},
		{"concerns", r.Concerns, maxResultNote},
		{"blocker", r.Blocker, maxResultNote},
	} {
		if err := checkResultText(f.name, f.value, f.limit); err != nil {
			return nil, err
		}
	}
	if err := checkResultPullRequests(r.PullRequests); err != nil {
		return nil, err
	}
	if err := checkResultEvidence(r); err != nil {
		return nil, err
	}
	return r, nil
}

func checkResultPullRequests(prs []string) error {
	if len(prs) > maxResultPRs {
		return ErrInvalidInput("pull_requests", fmt.Sprintf("%d pull requests is over the limit of %d. List the ones this task opened or changed.", len(prs), maxResultPRs))
	}
	for i, pr := range prs {
		field := fmt.Sprintf("pull_requests[%d]", i)
		if err := checkResultText(field, pr, maxResultCommand); err != nil {
			return err
		}
		if u, err := url.Parse(pr); err != nil || u.Scheme != "https" || u.Host == "" {
			return ErrInvalidInput(field, fmt.Sprintf("%q is not a full https URL, like https://github.com/owner/repo/pull/12.", pr))
		}
	}
	return nil
}

func checkResultEvidence(r *manifest.WorkerResult) error {
	if len(r.Evidence) > maxResultEvidence {
		return ErrInvalidInput("evidence", fmt.Sprintf("%d evidence items is over the limit of %d. Keep the checks that decide whether the work is done.", len(r.Evidence), maxResultEvidence))
	}
	for i, e := range r.Evidence {
		field := fmt.Sprintf("evidence[%d]", i)
		if strings.TrimSpace(e.Check) == "" {
			return ErrInvalidInput(field+".check", "Name the check, like \"unit tests\".")
		}
		if err := checkResultText(field+".check", e.Check, maxResultCheck); err != nil {
			return err
		}
		if err := checkResultText(field+".command", e.Command, maxResultCommand); err != nil {
			return err
		}
		switch e.Outcome {
		case manifest.EvidencePassed, manifest.EvidenceSkipped:
		case manifest.EvidenceFailed:
			if r.Status == manifest.WorkerResultDone {
				return ErrInvalidInput("status", fmt.Sprintf("status is done but the check %q failed. Fix it, or use done_with_concerns or failed.", e.Check))
			}
		default:
			return ErrInvalidInput(field+".outcome", fmt.Sprintf("outcome %q is not one of passed, failed, skipped.", e.Outcome))
		}
	}
	return nil
}

// checkResultText bounds a field and refuses control characters, because the
// text is typed into other sessions' terminals when a result is relayed.
func checkResultText(field, value string, limit int) error {
	if len(value) > limit {
		return ErrInvalidInput(field, fmt.Sprintf("%s is %d bytes, over the limit of %d. Shorten it; details belong in the pull request.", field, len(value), limit))
	}
	if strings.ContainsFunc(value, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }) {
		return ErrInvalidInput(field, field+" contains control characters. Send plain text without terminal color codes.")
	}
	return nil
}
