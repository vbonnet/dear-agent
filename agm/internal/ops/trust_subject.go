package ops

import (
	"errors"
	"fmt"
	"io/fs"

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

// lookupTrustSubject resolves the subject from storage through the canonical
// session resolver: by sessionID when the caller holds one, otherwise by
// sessionName (as an ID, name or UUID). Recording stays
// best-effort, so the caller still records the event when this fails, but the
// result says which of "no storage", "no such session" and "lookup failed"
// left the subject empty rather than collapsing them into "unknown".
func lookupTrustSubject(ctx *OpContext, sessionName, sessionID string) trustLookup {
	if ctx == nil || ctx.Storage == nil {
		return trustLookup{Attribution: TrustAttributionNoStorage}
	}
	identifier := sessionName
	if sessionID != "" {
		identifier = sessionID
	}
	m, err := resolveSessionByIdentifier(ctx, identifier)
	if err != nil {
		var opErr *OpError
		if errors.As(err, &opErr) && opErr.Code == ErrCodeSessionNotFound {
			return trustLookup{Attribution: TrustAttributionNotFound}
		}
		return trustLookup{Attribution: TrustAttributionLookupFailed, Err: err}
	}
	// The resolver also matches names and UUIDs. A session found that way
	// cannot stand in for a different stable ID the caller supplied.
	if sessionID != "" && m.SessionID != sessionID {
		return trustLookup{Attribution: TrustAttributionNotFound}
	}
	subject, err := trustSubjectFromManifest(m)
	if err != nil {
		return trustLookup{Subject: subject, SessionID: m.SessionID, Attribution: TrustAttributionModelUnverified, Err: err}
	}
	return trustLookup{Subject: subject, SessionID: m.SessionID, Attribution: TrustAttributionResolved}
}
