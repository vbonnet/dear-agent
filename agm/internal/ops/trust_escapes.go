package ops

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	gitpkg "github.com/vbonnet/dear-agent/agm/internal/git"
	"github.com/vbonnet/dear-agent/agm/internal/lock"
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
	if m == nil || m.Name == "" {
		return ErrInvalidInput("manifest", "a manifest with a session name is required")
	}
	subject, err := trustSubjectFromManifest(m)
	if err != nil {
		// Recording is best-effort, so the event still goes in, with the
		// harness and no model. The warning says only why the model is
		// missing: the append below may still fail and reports its own error.
		slog.Warn("Trust model unavailable: statusline unreadable", "session", m.Name, "error", err)
	}
	event := TrustEvent{
		Timestamp:   time.Now(),
		EventType:   eventType,
		Detail:      detail,
		SessionName: m.Name,
		SessionID:   m.SessionID,
	}
	event.Harness, event.Model = subject.Harness, subject.Model
	if pr.Number > 0 {
		event.Repo, event.PRNumber = pr.Repo, pr.Number
	}
	return appendTrustEvent(m.Name, event)
}

// EscapeRef is one red-main incident that CI attributed to a pull request.
type EscapeRef struct {
	PRNumber int    `json:"pr_number"`
	MainSHA  string `json:"main_sha"`
	Class    string `json:"class"`
	Source   string `json:"source,omitempty"` // where the marker was read, e.g. an issue URL
}

const escapeSHAHex = `[0-9a-fA-F]+`

var escapeMarkerPattern = regexp.MustCompile(`<!-- ci-escape: pr=(\d+) sha=(` + escapeSHAHex + `) class=([a-z-]+) -->`)
var escapeCommitPattern = regexp.MustCompile(`^` + escapeSHAHex + `$`)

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
	if req == nil || !gitpkg.ValidRepoSlug(req.Repo) {
		return nil, ErrInvalidInput("repo", "a GitHub repository (owner/name) is required")
	}
	// Direct callers can bypass the marker parser. Validate every key
	// before a malformed entry can leave an earlier one recorded.
	for i, esc := range req.Escapes {
		if esc.PRNumber <= 0 {
			return nil, ErrInvalidInput(fmt.Sprintf("escapes[%d].pr_number", i), "a positive pull request number is required")
		}
		if !escapeCommitPattern.MatchString(esc.MainSHA) {
			return nil, ErrInvalidInput(fmt.Sprintf("escapes[%d].main_sha", i), "a hexadecimal main commit SHA is required")
		}
	}

	// Reading the index, checking it and appending must be one step: two
	// imports that overlapped would each find the escape unrecorded and both
	// append it. A dry run writes nothing, so it needs no lock.
	if !req.DryRun {
		unlock, err := lockEscapeImport()
		if err != nil {
			return nil, ErrStorageError("trust-escapes", err)
		}
		defer unlock()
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
				// Escapes appended before this one stay recorded, and a rerun
				// skips them, so say how far the import got.
				return nil, ErrStorageError("trust-escapes", fmt.Errorf(
					"recording the escape from PR #%d for session %q, after %d escape(s) in this import were already recorded (rerun to record the rest): %w",
					esc.PRNumber, o.session, len(result.Recorded), err))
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
	session   string
	sessionID string
	subject   TrustSubject
	at        time.Time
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
		// A log that cannot be read in full may hide the session that opened a
		// pull request, or an escape already recorded for it. Attributing
		// without it could blame the wrong session or record a duplicate, so
		// fail rather than proceed on partial evidence.
		events, skipped, err := readTrustEventsCounted(sessionName)
		if err != nil {
			return nil, fmt.Errorf("read trust log for %s: %w", sessionName, err)
		}
		if skipped > 0 {
			return nil, fmt.Errorf("read trust log for %s: skipped %d malformed line(s)", sessionName, skipped)
		}
		for _, e := range events {
			idx.add(repo, sessionName, e)
		}
	}
	return idx, nil
}

// lockEscapeImport takes the cross-process lock that serializes escape
// imports, blocking until it is free, and returns the release.
func lockEscapeImport() (func(), error) {
	fl, err := lock.New(filepath.Join(trustDir(), ".escapes.lock"))
	if err != nil {
		return nil, fmt.Errorf("open escape import lock: %w", err)
	}
	if err := fl.Lock(); err != nil {
		_ = fl.Unlock()
		return nil, fmt.Errorf("take escape import lock: %w", err)
	}
	return func() { _ = fl.Unlock() }, nil
}

func (idx *escapeIndex) add(repo, sessionName string, e TrustEvent) {
	// GitHub matches owner and repository names without regard to case, so
	// an event that recorded MyOrg/MyRepo names the same PR as myorg/myrepo.
	if !strings.EqualFold(e.Repo, repo) || e.PRNumber <= 0 {
		return
	}
	if e.EventType == TrustEventEscapedFailure {
		idx.recorded[escapeKey(sessionName, e.PRNumber, escapeSHAFromDetail(e.Detail))] = true
		return
	}
	if prev, ok := idx.owners[e.PRNumber]; ok && !e.Timestamp.Before(prev.at) {
		return
	}
	idx.owners[e.PRNumber] = escapeOwner{session: sessionName, sessionID: e.SessionID, subject: TrustSubject{Harness: e.Harness, Model: e.Model}, at: e.Timestamp}
}

func appendEscapeEvent(repo string, o escapeOwner, esc EscapeRef) error {
	return appendTrustEvent(o.session, TrustEvent{
		Timestamp:   time.Now(),
		EventType:   TrustEventEscapedFailure,
		Detail:      escapeDetail(esc),
		SessionName: o.session,
		SessionID:   o.sessionID,
		Harness:     o.subject.Harness,
		Model:       o.subject.Model,
		Repo:        repo,
		PRNumber:    esc.PRNumber,
	})
}

// escapeKey identifies one escape for deduplication. Hex digits are case
// insensitive, so the SHA is folded here only: the recorded evidence keeps the
// spelling the marker used.
func escapeKey(session string, pr int, sha string) string {
	return fmt.Sprintf("%s|%d|%s", session, pr, strings.ToLower(sha))
}

func escapeDetail(e EscapeRef) string {
	d := fmt.Sprintf("main red at sha=%s, class=%s", e.MainSHA, e.Class)
	if e.Source != "" {
		d += ", source=" + e.Source
	}
	return d
}

var escapeDetailSHA = regexp.MustCompile(`sha=(` + escapeSHAHex + `)`)

func escapeSHAFromDetail(detail string) string {
	if m := escapeDetailSHA.FindStringSubmatch(detail); m != nil {
		return m[1]
	}
	return ""
}
