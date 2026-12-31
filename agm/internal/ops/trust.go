package ops

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/contracts"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

// TrustEventType classifies the type of trust event recorded.
type TrustEventType string

// Recognized TrustEventType values.
const (
	TrustEventSuccess            TrustEventType = "success"
	TrustEventFalseCompletion    TrustEventType = "false_completion"
	TrustEventStall              TrustEventType = "stall"
	TrustEventErrorLoop          TrustEventType = "error_loop"
	TrustEventPermissionChurn    TrustEventType = "permission_churn"
	TrustEventQualityGateFailure TrustEventType = "quality_gate_failure"
	// TrustEventGCArchived is recorded when a session is collected by the GC
	// pass rather than archived manually. Score impact is zero — it is an
	// informational audit marker, not a quality judgement.
	TrustEventGCArchived TrustEventType = "gc_archived"
	// TrustEventEscapedFailure is recorded when a pull request the session
	// opened is named by CI as having turned main red (see TrustRecordEscapes).
	// Score impact is zero: it is evidence for review, counted per subject,
	// not an automatic penalty.
	TrustEventEscapedFailure TrustEventType = "escaped_failure"
)

// ValidTrustEventTypes returns all recognized trust event types.
func ValidTrustEventTypes() []TrustEventType {
	return []TrustEventType{
		TrustEventSuccess,
		TrustEventFalseCompletion,
		TrustEventStall,
		TrustEventErrorLoop,
		TrustEventPermissionChurn,
		TrustEventQualityGateFailure,
		TrustEventGCArchived,
		TrustEventEscapedFailure,
	}
}

// IsValidTrustEventType reports whether t is a recognized trust event type.
func IsValidTrustEventType(t string) bool {
	for _, valid := range ValidTrustEventTypes() {
		if string(valid) == t {
			return true
		}
	}
	return false
}

// trustEventDeltas returns the score delta map from SLO contracts.
func trustEventDeltas() map[TrustEventType]int {
	slo := contracts.Load()
	result := make(map[TrustEventType]int, len(slo.TrustProtocol.EventDeltas))
	for k, v := range slo.TrustProtocol.EventDeltas {
		result[TrustEventType(k)] = v
	}
	return result
}

// RecordTrustEventForSession appends a trust event for sessionName without
// requiring an OpContext. It is the low-level helper used by archive and GC
// to record events automatically.
func RecordTrustEventForSession(sessionName string, eventType TrustEventType, detail string) error {
	return recordTrustEventWithSubject(sessionName, "", TrustSubject{}, eventType, detail)
}

// RecordTrustEventForManifest is RecordTrustEventForSession for callers that
// hold the session manifest: the event also records the session's harness and
// model, so evidence can be read per configuration (see TrustBySubject).
func RecordTrustEventForManifest(m *manifest.Manifest, eventType TrustEventType, detail string) error {
	return recordTrustEventWithPR(m, TrustPullRequest{}, eventType, detail)
}

func recordTrustEventWithSubject(sessionName, sessionID string, subject TrustSubject, eventType TrustEventType, detail string) error {
	event := TrustEvent{
		Timestamp:   time.Now(),
		EventType:   eventType,
		Detail:      detail,
		SessionName: sessionName,
		SessionID:   sessionID,
		Harness:     subject.Harness,
		Model:       subject.Model,
	}
	return appendTrustEvent(sessionName, event)
}

func trustBaseScore() int { return contracts.Load().TrustProtocol.BaseScore }
func trustMinScore() int  { return contracts.Load().TrustProtocol.MinScore }
func trustMaxScore() int  { return contracts.Load().TrustProtocol.MaxScore }

// TrustEvent represents a single trust event recorded for a session.
type TrustEvent struct {
	Timestamp   time.Time      `json:"timestamp"`
	EventType   TrustEventType `json:"event_type"`
	Detail      string         `json:"detail,omitempty"`
	SessionName string         `json:"session_name"`
	// SessionID is the stable ID of the session that recorded the event.
	// Logs are keyed by name, which an archived session's successor can
	// reuse, so the ID is what tells two sessions in one log apart. Empty on
	// older events and when the session could not be resolved.
	SessionID string `json:"session_id,omitempty"`
	// Harness and Model identify the configuration that did the work. They
	// are empty on events recorded before they existed, or when the session
	// manifest was not available.
	Harness string `json:"harness,omitempty"`
	Model   string `json:"model,omitempty"`
	// Repo ("owner/name") and PRNumber name the pull request the event is
	// about, when known: the session's open pull request at archive, or the
	// pull request CI named for an escaped failure.
	Repo     string `json:"repo,omitempty"`
	PRNumber int    `json:"pr_number,omitempty"`
}

// TrustRecordRequest is the input for recording a trust event.
type TrustRecordRequest struct {
	SessionName string `json:"session_name"`
	// SessionID, when the caller already holds the session, names it by its
	// stable ID for attribution. Names can be reused after archive, so
	// resolving the name again could pick up a namesake's harness and model.
	SessionID string `json:"session_id,omitempty"`
	EventType string `json:"event_type"`
	Detail    string `json:"detail,omitempty"`
}

// TrustRecordResult is the output after recording a trust event.
type TrustRecordResult struct {
	Event TrustEvent `json:"event"`
	// Attribution says how the event's harness and model were determined.
	Attribution TrustAttribution `json:"attribution"`
	// AttributionError is set when the session lookup failed, as opposed to
	// finding no such session; the event was still recorded, unattributed.
	AttributionError string `json:"attribution_error,omitempty"`
}

// TrustScoreRequest is the input for computing a trust score.
type TrustScoreRequest struct {
	SessionName string `json:"session_name"`
}

// TrustScoreBreakdown shows how many events of each type contributed.
type TrustScoreBreakdown struct {
	EventType TrustEventType `json:"event_type"`
	Count     int            `json:"count"`
	Delta     int            `json:"delta"`
}

// TrustScoreResult is the output of a trust score computation.
type TrustScoreResult struct {
	SessionName string                `json:"session_name"`
	Score       int                   `json:"score"`
	Breakdown   []TrustScoreBreakdown `json:"breakdown"`
	TotalEvents int                   `json:"total_events"`
}

// TrustHistoryRequest is the input for listing trust events.
type TrustHistoryRequest struct {
	SessionName string `json:"session_name"`
}

// TrustHistoryResult is the output of a trust history query.
type TrustHistoryResult struct {
	SessionName string       `json:"session_name"`
	Events      []TrustEvent `json:"events"`
	Total       int          `json:"total"`
}

// TrustLeaderboardEntry represents one session in the leaderboard.
type TrustLeaderboardEntry struct {
	SessionName string `json:"session_name"`
	Score       int    `json:"score"`
	TotalEvents int    `json:"total_events"`
}

// TrustLeaderboardResult is the output of the leaderboard query.
type TrustLeaderboardResult struct {
	Entries []TrustLeaderboardEntry `json:"entries"`
}

// trustDir returns the directory where trust JSONL files are stored.
func trustDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".agm", "trust")
}

// trustFilePath returns the JSONL file path for a given session.
func trustFilePath(sessionName string) string {
	return filepath.Join(trustDir(), sessionName+".jsonl")
}

// TrustRecord records a trust event for a session.
func TrustRecord(ctx *OpContext, req *TrustRecordRequest) (*TrustRecordResult, error) {
	if req.SessionName == "" {
		return nil, ErrInvalidInput("session_name", "session name is required")
	}
	if !IsValidTrustEventType(req.EventType) {
		valid := make([]string, len(ValidTrustEventTypes()))
		for i, t := range ValidTrustEventTypes() {
			valid[i] = string(t)
		}
		return nil, ErrInvalidInput("event_type",
			fmt.Sprintf("invalid event type %q; valid types: %v", req.EventType, valid))
	}

	lookup := lookupTrustSubject(ctx, req.SessionName, req.SessionID)
	event := TrustEvent{
		Timestamp:   time.Now(),
		EventType:   TrustEventType(req.EventType),
		Detail:      req.Detail,
		SessionName: req.SessionName,
		SessionID:   lookup.SessionID,
		Harness:     lookup.Subject.Harness,
		Model:       lookup.Subject.Model,
	}

	if event.SessionID == "" {
		// The lookup could not confirm the session, but a caller that holds
		// its manifest knows the ID; dropping it would merge this session
		// with any other of the same name.
		event.SessionID = req.SessionID
	}

	if err := appendTrustEvent(req.SessionName, event); err != nil {
		return nil, ErrStorageError("trust-record", err)
	}

	// Record negative trust events to error memory for learning loop
	//nolint:exhaustive // intentional partial: handles the relevant subset
	switch TrustEventType(req.EventType) {
	case TrustEventFalseCompletion:
		recordErrorMemory(
			"false completion: "+req.Detail,
			ErrMemCatFalseCompletion,
			"",
			"Review session logs; may indicate early termination or permission blocks",
			SourceAGMTrust,
			req.SessionName,
		)
	case TrustEventStall:
		recordErrorMemory(
			"stall: "+req.Detail,
			ErrMemCatStall,
			"",
			"Check for blocking errors or permission prompts",
			SourceAGMTrust,
			req.SessionName,
		)
	case TrustEventErrorLoop:
		recordErrorMemory(
			"error loop: "+req.Detail,
			ErrMemCatErrorLoop,
			"",
			"Send diagnostic to orchestrator or manually review error",
			SourceAGMTrust,
			req.SessionName,
		)
	case TrustEventQualityGateFailure:
		recordErrorMemory(
			"quality gate failure: "+req.Detail,
			ErrMemCatQualityGate,
			"",
			"Review gate output and fix failing checks",
			SourceAGMTrust,
			req.SessionName,
		)
	}

	result := &TrustRecordResult{Event: event, Attribution: lookup.Attribution}
	if lookup.Err != nil {
		result.AttributionError = lookup.Err.Error()
	}
	return result, nil
}

// TrustScore computes the trust score for a session.
func TrustScore(_ *OpContext, req *TrustScoreRequest) (*TrustScoreResult, error) {
	if req.SessionName == "" {
		return nil, ErrInvalidInput("session_name", "session name is required")
	}

	events, err := readTrustEvents(req.SessionName)
	if err != nil {
		return nil, ErrStorageError("trust-score", err)
	}

	return computeScore(req.SessionName, events), nil
}

// TrustHistory returns the trust event history for a session.
func TrustHistory(_ *OpContext, req *TrustHistoryRequest) (*TrustHistoryResult, error) {
	if req.SessionName == "" {
		return nil, ErrInvalidInput("session_name", "session name is required")
	}

	events, err := readTrustEvents(req.SessionName)
	if err != nil {
		return nil, ErrStorageError("trust-history", err)
	}

	return &TrustHistoryResult{
		SessionName: req.SessionName,
		Events:      events,
		Total:       len(events),
	}, nil
}

// TrustLeaderboard returns all sessions ranked by trust score.
func TrustLeaderboard(_ *OpContext) (*TrustLeaderboardResult, error) {
	dir := trustDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return &TrustLeaderboardResult{}, nil
		}
		return nil, ErrStorageError("trust-leaderboard", err)
	}

	var leaderboard []TrustLeaderboardEntry
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if filepath.Ext(name) != ".jsonl" {
			continue
		}
		sessionName := name[:len(name)-len(".jsonl")]
		events, err := readTrustEvents(sessionName)
		if err != nil {
			continue
		}
		result := computeScore(sessionName, events)
		leaderboard = append(leaderboard, TrustLeaderboardEntry{
			SessionName: sessionName,
			Score:       result.Score,
			TotalEvents: result.TotalEvents,
		})
	}

	sort.Slice(leaderboard, func(i, j int) bool {
		return leaderboard[i].Score > leaderboard[j].Score
	})

	return &TrustLeaderboardResult{Entries: leaderboard}, nil
}

// computeScore calculates the trust score from a list of events.
func computeScore(sessionName string, events []TrustEvent) *TrustScoreResult {
	counts := make(map[TrustEventType]int)
	for _, e := range events {
		counts[e.EventType]++
	}

	score := trustBaseScore()
	var breakdown []TrustScoreBreakdown
	for _, et := range ValidTrustEventTypes() {
		count := counts[et]
		if count == 0 {
			continue
		}
		delta := trustEventDeltas()[et] * count
		score += delta
		breakdown = append(breakdown, TrustScoreBreakdown{
			EventType: et,
			Count:     count,
			Delta:     delta,
		})
	}

	if score < trustMinScore() {
		score = trustMinScore()
	}
	if score > trustMaxScore() {
		score = trustMaxScore()
	}

	return &TrustScoreResult{
		SessionName: sessionName,
		Score:       score,
		Breakdown:   breakdown,
		TotalEvents: len(events),
	}
}

// appendTrustEvent appends a trust event to the session's JSONL file.
func appendTrustEvent(sessionName string, event TrustEvent) error {
	path := trustFilePath(sessionName)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create trust directory: %w", err)
	}

	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open trust log: %w", err)
	}
	defer f.Close()

	data, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("marshal trust event: %w", err)
	}

	// Start a new line after a last record that was cut off or saved without its
	// newline. Joined to it, neither could be read again.
	last := make([]byte, 1)
	info, err := f.Stat()
	if err == nil && info.Size() > 0 {
		_, err = f.ReadAt(last, info.Size()-1)
	}
	if err != nil {
		return fmt.Errorf("read end of trust log: %w", err)
	}
	if info.Size() > 0 && last[0] != '\n' {
		data = append([]byte{'\n'}, data...)
	}

	if _, err := f.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("write trust event: %w", err)
	}

	return nil
}

// readTrustEvents reads all trust events for a session from its JSONL file,
// skipping lines that are not valid events.
func readTrustEvents(sessionName string) ([]TrustEvent, error) {
	events, _, err := readTrustEventsCounted(sessionName)
	return events, err
}

// readTrustEventsCounted is readTrustEvents that also says how many
// non-empty lines it skipped because they were not valid events, so a
// caller that reports completeness can tell a clean log from a damaged one.
func readTrustEventsCounted(sessionName string) ([]TrustEvent, int, error) {
	path := trustFilePath(sessionName)
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0, nil
		}
		return nil, 0, fmt.Errorf("open trust log: %w", err)
	}
	defer f.Close()

	var events []TrustEvent
	skipped := 0
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var event TrustEvent
		if err := json.Unmarshal(line, &event); err != nil || event.EventType == "" {
			skipped++
			continue
		}
		events = append(events, event)
	}

	if err := scanner.Err(); err != nil {
		return events, skipped, fmt.Errorf("read trust log: %w", err)
	}

	return events, skipped, nil
}
