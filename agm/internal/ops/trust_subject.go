package ops

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/agent"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/session"
)

// TrustSubject identifies the configuration that did a piece of work. Trust
// events are stored per session, but sessions usually live for one task, so
// evidence only accumulates when it is read per subject.
type TrustSubject struct {
	Harness string `json:"harness,omitempty"`
	Model   string `json:"model,omitempty"`
}

// trustSubjectFromManifest reads the subject from a session manifest. The
// model is the one the session's statusline reports running, when there is
// one, since the requested model is not always the one that did the work;
// otherwise it is the requested model, resolved to its full ID by the same
// owner session creation uses, so "5.5" and "gpt-5.5" pool as one model. A
// statusline file that exists but
// cannot be read is an error, not "no report": the subject then carries the
// harness and no model, and the caller must say why the model is missing.
func trustSubjectFromManifest(m *manifest.Manifest) (TrustSubject, error) {
	if m == nil {
		return TrustSubject{}, nil
	}
	subject := TrustSubject{Harness: m.Harness, Model: requestedModelID(m.Harness, m.Model)}
	reported, err := reportedModelID(m.Claude.UUID)
	if err != nil {
		// The requested model may not be the one that did the work, and
		// recording it would file the evidence under a model unchecked, so
		// the model is left unknown; the harness still holds.
		subject.Model = ""
		return subject, fmt.Errorf("read statusline model for %s: %w", m.Name, err)
	}
	if reported != "" {
		subject.Model = reported
	}
	return subject, nil
}

// requestedModelID resolves the model a session asked for to the full ID its
// harness runs, keeping an unknown or empty value as it is.
func requestedModelID(harness, model string) string {
	if model == "" || harness == "" {
		return model
	}
	if resolved := agent.ResolveModelFullName(harness, model); resolved != "" {
		return resolved
	}
	return model
}

// reportedModelID returns the model ID the statusline last wrote for a
// Claude session: "" with no error when the session has no statusline file,
// an error when the file exists but cannot be read or parsed. It reads the
// same file as the status line collector, and reports the model's ID rather
// than its display name so it matches the requested model's form.
func reportedModelID(claudeUUID string) (string, error) {
	if claudeUUID == "" {
		return "", nil
	}
	sl, err := session.ReadStatusLineFile(claudeUUID)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return sl.Model.ID, nil
}

// TrustAttribution says how an event's subject was determined, so an event
// recorded without a harness and model can be told apart from one whose
// lookup failed.
type TrustAttribution string

// Recognized TrustAttribution values.
const (
	// TrustAttributionResolved: the session was found and its subject used.
	TrustAttributionResolved TrustAttribution = "resolved"
	// TrustAttributionNoStorage: the caller gave no storage to look in.
	TrustAttributionNoStorage TrustAttribution = "no_storage"
	// TrustAttributionNotFound: storage answered and has no such session.
	TrustAttributionNotFound TrustAttribution = "not_found"
	// TrustAttributionLookupFailed: storage could not answer.
	TrustAttributionLookupFailed TrustAttribution = "lookup_failed"
	// TrustAttributionModelUnverified: the session was found, but its
	// statusline file exists but could not be read, so the model is left
	// unknown rather than assumed to be the requested one.
	TrustAttributionModelUnverified TrustAttribution = "model_unverified"
)

// trustLookup is what lookupTrustSubject learned about a session.
type trustLookup struct {
	Subject     TrustSubject
	SessionID   string
	Attribution TrustAttribution
	Err         error
}

// lookupTrustSubject uses only the exact sessionID when the caller holds
// one, otherwise it resolves sessionName as an ID, name or UUID. Recording stays
// best-effort, so the caller still records the event when this fails, but the
// result says which of "no storage", "no such session" and "lookup failed"
// left the subject empty rather than collapsing them into "unknown".
func lookupTrustSubject(ctx *OpContext, sessionName, sessionID string) trustLookup {
	if ctx == nil || ctx.Storage == nil {
		return trustLookup{Attribution: TrustAttributionNoStorage}
	}
	var m *manifest.Manifest
	var err error
	if sessionID != "" {
		m, err = ctx.Storage.GetSession(sessionID)
	} else {
		m, err = resolveSessionByIdentifier(ctx, sessionName)
	}
	if err != nil {
		if isSessionNotFound(err) {
			return trustLookup{Attribution: TrustAttributionNotFound}
		}
		return trustLookup{Attribution: TrustAttributionLookupFailed, Err: err}
	}
	if m == nil || (sessionID != "" && m.SessionID != sessionID) {
		return trustLookup{Attribution: TrustAttributionNotFound}
	}
	subject, err := trustSubjectFromManifest(m)
	if err != nil {
		return trustLookup{Subject: subject, SessionID: m.SessionID, Attribution: TrustAttributionModelUnverified, Err: err}
	}
	return trustLookup{Subject: subject, SessionID: m.SessionID, Attribution: TrustAttributionResolved}
}

// TrustSubjectGroup selects how TrustBySubject groups events.
type TrustSubjectGroup string

// Recognized TrustSubjectGroup values.
const (
	TrustGroupHarness      TrustSubjectGroup = "harness"
	TrustGroupModel        TrustSubjectGroup = "model"
	TrustGroupHarnessModel TrustSubjectGroup = "harness-model"
)

// UnknownTrustSubject labels events recorded without a harness or model.
const UnknownTrustSubject = "unknown"

// TrustBySubjectRequest is the input for TrustBySubject.
type TrustBySubjectRequest struct {
	By TrustSubjectGroup `json:"by"`
	// Since, when set, keeps only events at or after it, so a Retro can read
	// the evidence for its own window.
	Since time.Time `json:"since,omitzero"`
}

// TrustSubjectEntry is the evidence recorded for one subject. It reports
// counts, not a score: the reader judges what the counts mean.
type TrustSubjectEntry struct {
	Subject     string                 `json:"subject"`
	Sessions    int                    `json:"sessions"`
	TotalEvents int                    `json:"total_events"`
	Counts      map[TrustEventType]int `json:"counts"`
}

// TrustBySubjectResult is the output of TrustBySubject.
type TrustBySubjectResult struct {
	By      TrustSubjectGroup   `json:"by"`
	Since   time.Time           `json:"since,omitzero"`
	Entries []TrustSubjectEntry `json:"entries"`
	// Incomplete names the sessions whose trust log could not be read to the
	// end. Their events up to the failure are counted; the rest are missing,
	// so the counts are a lower bound whenever this is non-empty.
	Incomplete []TrustReadFailure `json:"incomplete,omitempty"`
}

// TrustReadFailure is one trust log that could not be read in full.
type TrustReadFailure struct {
	SessionName string `json:"session_name"`
	Error       string `json:"error"`
}

// TrustBySubject pools every session's trust events by harness, model, or
// both, so evidence about a configuration builds up across sessions.
func TrustBySubject(_ *OpContext, req *TrustBySubjectRequest) (*TrustBySubjectResult, error) {
	by, since := TrustGroupHarnessModel, time.Time{}
	if req != nil && req.By != "" {
		by = req.By
	}
	if req != nil {
		since = req.Since
	}
	switch by {
	case TrustGroupHarness, TrustGroupModel, TrustGroupHarnessModel:
	default:
		return nil, ErrInvalidInput("by", "must be one of: harness, model, harness-model")
	}

	files, err := os.ReadDir(trustDir())
	if err != nil {
		if os.IsNotExist(err) {
			// An empty list, not null: JSON readers should not have to
			// tell "no subjects" from a missing field.
			return &TrustBySubjectResult{By: by, Since: since, Entries: []TrustSubjectEntry{}}, nil
		}
		return nil, ErrStorageError("trust-by-subject", err)
	}

	groups := subjectGroups{}
	var incomplete []TrustReadFailure
	for _, f := range files {
		if f.IsDir() || filepath.Ext(f.Name()) != ".jsonl" {
			continue
		}
		sessionName := f.Name()[:len(f.Name())-len(".jsonl")]
		events, skipped, err := readTrustEventsCounted(sessionName)
		switch {
		case err != nil:
			incomplete = append(incomplete, TrustReadFailure{SessionName: sessionName, Error: err.Error()})
		case skipped > 0:
			incomplete = append(incomplete, TrustReadFailure{SessionName: sessionName, Error: fmt.Sprintf("skipped %d malformed line(s)", skipped)})
		}
		for _, e := range events {
			if since.IsZero() || !e.Timestamp.Before(since) {
				groups.add(trustSubjectKey(by, e), trustSessionKey(sessionName, e), e.EventType)
			}
		}
	}

	return &TrustBySubjectResult{By: by, Since: since, Entries: groups.entries(), Incomplete: incomplete}, nil
}

// subjectGroups accumulates pooled evidence per subject key.
type subjectGroups map[string]*subjectGroup

type subjectGroup struct {
	sessions map[string]bool
	entry    TrustSubjectEntry
}

func (gs subjectGroups) add(key, sessionKey string, et TrustEventType) {
	g, ok := gs[key]
	if !ok {
		g = &subjectGroup{
			sessions: map[string]bool{},
			entry:    TrustSubjectEntry{Subject: key, Counts: map[TrustEventType]int{}},
		}
		gs[key] = g
	}
	g.sessions[sessionKey] = true
	g.entry.TotalEvents++
	g.entry.Counts[et]++
}

// entries returns the groups sorted by event count, then subject.
func (gs subjectGroups) entries() []TrustSubjectEntry {
	// Never nil: an empty directory or a window that filters out every event
	// still reports "entries": [] to JSON readers.
	out := make([]TrustSubjectEntry, 0, len(gs))
	for _, g := range gs {
		g.entry.Sessions = len(g.sessions)
		out = append(out, g.entry)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].TotalEvents != out[j].TotalEvents {
			return out[i].TotalEvents > out[j].TotalEvents
		}
		return out[i].Subject < out[j].Subject
	})
	return out
}

// trustSessionKey identifies the session an event belongs to. Logs are keyed
// by session name and archived names can be reused, so one log can hold
// several sessions; the session ID stamped on newer events tells them apart.
// Events from before IDs were stamped count as one session per log.
func trustSessionKey(logName string, e TrustEvent) string {
	if e.SessionID != "" {
		return "id:" + e.SessionID
	}
	return "log:" + logName
}

func trustSubjectKey(by TrustSubjectGroup, e TrustEvent) string {
	orUnknown := func(s string) string {
		if s == "" {
			return UnknownTrustSubject
		}
		return s
	}
	switch by {
	case TrustGroupHarness:
		return orUnknown(e.Harness)
	case TrustGroupModel:
		return orUnknown(e.Model)
	case TrustGroupHarnessModel:
		return orUnknown(e.Harness) + "/" + orUnknown(e.Model)
	default:
		return UnknownTrustSubject
	}
}
