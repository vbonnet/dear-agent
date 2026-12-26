package ops

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

// TrustPullRequest names a pull request a trust event is about.
type TrustPullRequest struct {
	Repo   string
	Number int
}

// recordTrustEventWithPR records an event for the manifest's session with its
// subject and, when pr.Number is set, the pull request it concerns.
func recordTrustEventWithPR(m *manifest.Manifest, pr TrustPullRequest, eventType TrustEventType, detail string) error {
	event := TrustEvent{
		Timestamp:   time.Now(),
		EventType:   eventType,
		Detail:      detail,
		SessionName: m.Name,
	}
	subject := trustSubjectFromManifest(m)
	event.Harness, event.Model = subject.Harness, subject.Model
	if pr.Number > 0 {
		event.Repo, event.PRNumber = pr.Repo, pr.Number
	}
	return appendTrustEvent(m.Name, event)
}

var remoteSlugPattern = regexp.MustCompile(`github\.com[:/]+([^/\s]+)/([^/\s]+?)(?:\.git)?/?$`)

// RepoSlugFromRemote turns a GitHub remote URL (https or ssh) into
// "owner/name". It returns "" for anything it cannot read as a GitHub remote.
func RepoSlugFromRemote(remote string) string {
	m := remoteSlugPattern.FindStringSubmatch(strings.TrimSpace(remote))
	if m == nil {
		return ""
	}
	return m[1] + "/" + m[2]
}

// EscapeRef is one red-main incident that CI attributed to a pull request.
type EscapeRef struct {
	PRNumber int    `json:"pr_number"`
	MainSHA  string `json:"main_sha"`
	Class    string `json:"class"`
	Source   string `json:"source,omitempty"` // where the marker was read, e.g. an issue URL
}

var escapeMarkerPattern = regexp.MustCompile(`<!-- ci-escape: pr=(\d+) sha=([0-9a-fA-F]+) class=([a-z-]+) -->`)

// ParseEscapeMarkers reads the ci-escape markers that pkg/cihealth writes into
// incident briefs (Retro.EscapeMarker). Text without markers yields nothing.
func ParseEscapeMarkers(text, source string) []EscapeRef {
	var refs []EscapeRef
	for _, m := range escapeMarkerPattern.FindAllStringSubmatch(text, -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil || n <= 0 {
			continue
		}
		refs = append(refs, EscapeRef{PRNumber: n, MainSHA: m[2], Class: m[3], Source: source})
	}
	return refs
}

// TrustRecordEscapesRequest is the input for TrustRecordEscapes.
type TrustRecordEscapesRequest struct {
	Repo    string      `json:"repo"`
	Escapes []EscapeRef `json:"escapes"`
	DryRun  bool        `json:"dry_run,omitempty"`
}

// TrustEscapeRecord is one escaped_failure event recorded (or, on a dry run,
// that would be recorded).
type TrustEscapeRecord struct {
	SessionName string    `json:"session_name"`
	Escape      EscapeRef `json:"escape"`
}

// TrustRecordEscapesResult is the output of TrustRecordEscapes.
type TrustRecordEscapesResult struct {
	Recorded        []TrustEscapeRecord `json:"recorded"`
	AlreadyRecorded int                 `json:"already_recorded"`
	// Unmatched lists pull requests no session recorded opening, usually
	// because the work was done outside AGM or archived before this was kept.
	Unmatched []int `json:"unmatched,omitempty"`
}

// TrustRecordEscapes attributes each escape to the session whose archive
// event named the same pull request, and records an escaped_failure event for
// it. It is idempotent: an escape already recorded for a session (same pull
// request and main commit) is skipped.
func TrustRecordEscapes(_ *OpContext, req *TrustRecordEscapesRequest) (*TrustRecordEscapesResult, error) {
	if req == nil || req.Repo == "" {
		return nil, ErrInvalidInput("repo", "repository (owner/name) is required")
	}

	idx, err := indexEscapeOwners(req.Repo)
	if err != nil {
		return nil, ErrStorageError("trust-escapes", err)
	}

	result := &TrustRecordEscapesResult{}
	unmatched := map[int]bool{}
	for _, esc := range req.Escapes {
		o, ok := idx.owners[esc.PRNumber]
		if !ok {
			unmatched[esc.PRNumber] = true
			continue
		}
		key := escapeKey(o.session, esc.PRNumber, esc.MainSHA)
		if idx.recorded[key] {
			result.AlreadyRecorded++
			continue
		}
		idx.recorded[key] = true
		if !req.DryRun {
			if err := appendEscapeEvent(req.Repo, o, esc); err != nil {
				return nil, ErrStorageError("trust-escapes", err)
			}
		}
		result.Recorded = append(result.Recorded, TrustEscapeRecord{SessionName: o.session, Escape: esc})
	}
	for n := range unmatched {
		result.Unmatched = append(result.Unmatched, n)
	}
	sort.Ints(result.Unmatched)
	return result, nil
}

// escapeOwner is the session a pull request is attributed to.
type escapeOwner struct {
	session string
	subject TrustSubject
	at      time.Time
}

// escapeIndex is what the trust store already says about one repository.
type escapeIndex struct {
	// owners maps a pull request to the earliest session that named it. Later
	// sessions on the same pull request (a merge-loop fix-up, say) worked on
	// someone else's change, so the escape is not theirs.
	owners map[int]escapeOwner
	// recorded holds the session|pr|sha keys already recorded as escapes.
	recorded map[string]bool
}

func indexEscapeOwners(repo string) (*escapeIndex, error) {
	idx := &escapeIndex{owners: map[int]escapeOwner{}, recorded: map[string]bool{}}
	files, err := os.ReadDir(trustDir())
	if err != nil {
		if os.IsNotExist(err) {
			return idx, nil
		}
		return nil, err
	}
	for _, f := range files {
		if f.IsDir() || filepath.Ext(f.Name()) != ".jsonl" {
			continue
		}
		sessionName := strings.TrimSuffix(f.Name(), ".jsonl")
		events, err := readTrustEvents(sessionName)
		if err != nil {
			continue
		}
		for _, e := range events {
			idx.add(repo, sessionName, e)
		}
	}
	return idx, nil
}

func (idx *escapeIndex) add(repo, sessionName string, e TrustEvent) {
	if e.Repo != repo || e.PRNumber <= 0 {
		return
	}
	if e.EventType == TrustEventEscapedFailure {
		idx.recorded[escapeKey(sessionName, e.PRNumber, escapeSHAFromDetail(e.Detail))] = true
		return
	}
	if prev, ok := idx.owners[e.PRNumber]; ok && !e.Timestamp.Before(prev.at) {
		return
	}
	idx.owners[e.PRNumber] = escapeOwner{session: sessionName, subject: TrustSubject{Harness: e.Harness, Model: e.Model}, at: e.Timestamp}
}

func appendEscapeEvent(repo string, o escapeOwner, esc EscapeRef) error {
	return appendTrustEvent(o.session, TrustEvent{
		Timestamp:   time.Now(),
		EventType:   TrustEventEscapedFailure,
		Detail:      escapeDetail(esc),
		SessionName: o.session,
		Harness:     o.subject.Harness,
		Model:       o.subject.Model,
		Repo:        repo,
		PRNumber:    esc.PRNumber,
	})
}

func escapeKey(session string, pr int, sha string) string {
	return fmt.Sprintf("%s|%d|%s", session, pr, sha)
}

func escapeDetail(e EscapeRef) string {
	d := fmt.Sprintf("main red at sha=%s, class=%s", e.MainSHA, e.Class)
	if e.Source != "" {
		d += ", source=" + e.Source
	}
	return d
}

var escapeDetailSHA = regexp.MustCompile(`sha=([0-9a-fA-F]+)`)

func escapeSHAFromDetail(detail string) string {
	if m := escapeDetailSHA.FindStringSubmatch(detail); m != nil {
		return m[1]
	}
	return ""
}
