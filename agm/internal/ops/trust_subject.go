package ops

import (
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

// TrustSubject identifies the configuration that did a piece of work. Trust
// events are stored per session, but sessions usually live for one task, so
// evidence only accumulates when it is read per subject.
type TrustSubject struct {
	Harness string `json:"harness,omitempty"`
	Model   string `json:"model,omitempty"`
}

// trustSubjectFromManifest reads the subject from a session manifest. The
// model prefers the last model the statusline reported over the requested one.
func trustSubjectFromManifest(m *manifest.Manifest) TrustSubject {
	if m == nil {
		return TrustSubject{}
	}
	return TrustSubject{Harness: m.Harness, Model: model(m)}
}

// lookupTrustSubject resolves the subject for sessionName from storage. It is
// best-effort: without storage, or when the session is unknown, the subject is
// empty and the event is still recorded.
func lookupTrustSubject(ctx *OpContext, sessionName string) TrustSubject {
	if ctx == nil || ctx.Storage == nil {
		return TrustSubject{}
	}
	m, err := ctx.Storage.GetSession(sessionName)
	if err != nil {
		return TrustSubject{}
	}
	return trustSubjectFromManifest(m)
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
			return &TrustBySubjectResult{By: by, Since: since}, nil
		}
		return nil, ErrStorageError("trust-by-subject", err)
	}

	groups := subjectGroups{}
	for _, f := range files {
		if f.IsDir() || filepath.Ext(f.Name()) != ".jsonl" {
			continue
		}
		sessionName := f.Name()[:len(f.Name())-len(".jsonl")]
		events, err := readTrustEvents(sessionName)
		if err != nil {
			continue
		}
		for _, e := range events {
			if since.IsZero() || !e.Timestamp.Before(since) {
				groups.add(trustSubjectKey(by, e), sessionName, e.EventType)
			}
		}
	}

	return &TrustBySubjectResult{By: by, Since: since, Entries: groups.entries()}, nil
}

// subjectGroups accumulates pooled evidence per subject key.
type subjectGroups map[string]*subjectGroup

type subjectGroup struct {
	sessions map[string]bool
	entry    TrustSubjectEntry
}

func (gs subjectGroups) add(key, sessionName string, et TrustEventType) {
	g, ok := gs[key]
	if !ok {
		g = &subjectGroup{
			sessions: map[string]bool{},
			entry:    TrustSubjectEntry{Subject: key, Counts: map[TrustEventType]int{}},
		}
		gs[key] = g
	}
	g.sessions[sessionName] = true
	g.entry.TotalEvents++
	g.entry.Counts[et]++
}

// entries returns the groups sorted by event count, then subject.
func (gs subjectGroups) entries() []TrustSubjectEntry {
	var out []TrustSubjectEntry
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
