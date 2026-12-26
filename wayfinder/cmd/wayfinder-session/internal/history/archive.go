package history

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// QuickRecoveryWindow is the cut-off for counting a rejected phase completion
// as recovered quickly. A short recovery suggests the gate caught a formatting
// problem rather than prompting new work.
const QuickRecoveryWindow = 2 * time.Minute

// maxArchiveLine bounds one history record; longer lines are counted as
// unreadable rather than decoded.
const maxArchiveLine = 1 << 20

// DurationSummary describes a set of durations by count and quartiles.
type DurationSummary struct {
	Count  int           `json:"count"`
	P25    time.Duration `json:"p25_ns"`
	Median time.Duration `json:"median_ns"`
	P75    time.Duration `json:"p75_ns"`
}

// PhaseSummary aggregates one canonical phase across every scanned session.
type PhaseSummary struct {
	Phase             string          `json:"phase"`
	SessionsCompleted int             `json:"sessions_completed"`
	Duration          DurationSummary `json:"duration"`
	Rejections        int             `json:"rejections"`
	RewindsTo         int             `json:"rewinds_to"`
}

// ArchiveReport summarizes the canonical-phase events in every Wayfinder
// history log under a directory tree. It describes how sessions actually move
// through the phases; it does not judge whether the work they produced was good.
type ArchiveReport struct {
	Root                  string          `json:"root"`
	HistoryFiles          int             `json:"history_files"`
	DuplicateFiles        int             `json:"duplicate_files"`
	UnreadableLines       int             `json:"unreadable_lines"`
	Sessions              int             `json:"sessions"`
	Phases                []PhaseSummary  `json:"phases"`
	Rejections            int             `json:"rejections"`
	SessionsWithRejection int             `json:"sessions_with_rejection"`
	RejectionRecovery     DurationSummary `json:"rejection_recovery"`
	QuickRecoveries       int             `json:"quick_recoveries"`
	Rewinds               int             `json:"rewinds"`
}

// ScanArchive walks root, reads every history log once (byte-identical copies
// are counted as duplicates and skipped), and aggregates the canonical-phase
// events. Lines that are not valid events are counted, not fatal, because an
// archive spans schema generations. Symbolic links, Git internals and each
// project's .wayfinder metadata (which holds rewind snapshots) are skipped.
func ScanArchive(root string) (ArchiveReport, error) {
	report := ArchiveReport{Root: root}
	agg := newArchiveAggregate()
	seen := map[[sha256.Size]byte]bool{}

	dir, err := os.OpenRoot(root)
	if err != nil {
		return ArchiveReport{}, fmt.Errorf("open archive root: %w", err)
	}
	defer func() { _ = dir.Close() }()

	walkErr := fs.WalkDir(dir.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// .git holds no sessions. .wayfinder holds a project's internal
			// metadata, including rewind snapshots that copy the live history
			// as a prefix; counting them would score one session several times.
			if d.Name() == ".git" || d.Name() == ".wayfinder" {
				return fs.SkipDir
			}
			return nil
		}
		if d.Name() != HistoryFilename || !d.Type().IsRegular() {
			return nil
		}
		// Reading through the opened root keeps every access inside it even
		// if the tree changes while it is walked.
		data, err := dir.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", filepath.Join(root, path), err)
		}
		report.HistoryFiles++
		sum := sha256.Sum256(data)
		if seen[sum] {
			report.DuplicateFiles++
			return nil
		}
		seen[sum] = true
		events, unreadable := decodeArchiveEvents(data)
		report.UnreadableLines += unreadable
		agg.addSession(events)
		return nil
	})
	if walkErr != nil {
		return ArchiveReport{}, walkErr
	}
	agg.fill(&report)
	return report, nil
}

// decodeArchiveEvents parses JSON Lines and returns the decodable events plus
// the count of lines that could not be decoded, including oversized lines.
func decodeArchiveEvents(data []byte) ([]Event, int) {
	var events []Event
	unreadable := 0
	for raw := range bytes.SplitSeq(data, []byte("\n")) {
		line := bytes.TrimSpace(raw)
		if len(line) == 0 {
			continue
		}
		var e Event
		if len(line) > maxArchiveLine || json.Unmarshal(line, &e) != nil || e.Timestamp.IsZero() {
			unreadable++
			continue
		}
		events = append(events, e)
	}
	return events, unreadable
}

// archiveEventKind normalizes the event type names written by successive
// schema generations to one vocabulary.
func archiveEventKind(eventType string) string {
	kind := strings.TrimPrefix(eventType, "wayfinder.")
	if kind == "rewind.logged" {
		return EventTypeRewind
	}
	return kind
}

type archiveAggregate struct {
	completed  map[string]int
	durations  map[string][]time.Duration
	rejections map[string]int
	rewinds    map[string]int
	recoveries []time.Duration
	sessions   int
	rejected   int
	rewindAll  int
	rejectAll  int
}

func newArchiveAggregate() *archiveAggregate {
	return &archiveAggregate{
		completed:  map[string]int{},
		durations:  map[string][]time.Duration{},
		rejections: map[string]int{},
		rewinds:    map[string]int{},
	}
}

// addSession folds one history log into the aggregate. Only events naming a
// canonical phase count; a log with none is not a session of the current model.
func (a *archiveAggregate) addSession(events []Event) {
	sort.SliceStable(events, func(i, j int) bool { return events[i].Timestamp.Before(events[j].Timestamp) })

	started := map[string]time.Time{}
	firstRejection := map[string]time.Time{}
	completed := map[string]bool{}
	canonical := false
	sessionRejections := 0

	for _, e := range events {
		if !status.IsValidV2Phase(e.Phase) {
			continue
		}
		canonical = true
		switch archiveEventKind(e.Type) {
		case "phase.started":
			started[e.Phase] = e.Timestamp
			delete(firstRejection, e.Phase)
		case "phase.completed":
			if t, ok := started[e.Phase]; ok {
				a.durations[e.Phase] = append(a.durations[e.Phase], e.Timestamp.Sub(t))
				delete(started, e.Phase)
			}
			if t, ok := firstRejection[e.Phase]; ok {
				a.recoveries = append(a.recoveries, e.Timestamp.Sub(t))
				delete(firstRejection, e.Phase)
			}
			completed[e.Phase] = true
		case EventTypeValidationFailed:
			a.rejections[e.Phase]++
			a.rejectAll++
			sessionRejections++
			// Only a refused completion while the phase is open measures
			// recovery; a refused start never reaches completion work.
			if _, open := started[e.Phase]; open && rejectedOperation(e) == OperationComplete {
				if _, seen := firstRejection[e.Phase]; !seen {
					firstRejection[e.Phase] = e.Timestamp
				}
			}
		case EventTypeRewind:
			a.rewinds[e.Phase]++
			a.rewindAll++
		}
	}
	if !canonical {
		return
	}
	a.sessions++
	if sessionRejections > 0 {
		a.rejected++
	}
	for phase := range completed {
		a.completed[phase]++
	}
}

// rejectedOperation names the transition a validation.failed event refused.
// Events written since the operation field exists carry it; older events are
// read from their error text, whose "cannot start" prefix marks a refused
// start. Anything else is taken as a refused completion.
func rejectedOperation(e Event) string {
	if op, ok := e.Data["operation"].(string); ok && op != "" {
		return op
	}
	if msg, ok := e.Data["error"].(string); ok && strings.HasPrefix(msg, "cannot start") {
		return OperationStart
	}
	return OperationComplete
}

func (a *archiveAggregate) fill(r *ArchiveReport) {
	r.Sessions = a.sessions
	r.Rejections = a.rejectAll
	r.SessionsWithRejection = a.rejected
	r.Rewinds = a.rewindAll
	r.RejectionRecovery = summarizeDurations(a.recoveries)
	for _, d := range a.recoveries {
		if d <= QuickRecoveryWindow {
			r.QuickRecoveries++
		}
	}
	for _, phase := range status.AllPhases() {
		r.Phases = append(r.Phases, PhaseSummary{
			Phase:             phase,
			SessionsCompleted: a.completed[phase],
			Duration:          summarizeDurations(a.durations[phase]),
			Rejections:        a.rejections[phase],
			RewindsTo:         a.rewinds[phase],
		})
	}
}

// summarizeDurations returns nearest-rank quartiles of ds.
func summarizeDurations(ds []time.Duration) DurationSummary {
	if len(ds) == 0 {
		return DurationSummary{}
	}
	sorted := append([]time.Duration(nil), ds...)
	slices.Sort(sorted)
	at := func(q float64) time.Duration { return sorted[int(q*float64(len(sorted)-1)+0.5)] }
	return DurationSummary{Count: len(sorted), P25: at(0.25), Median: at(0.5), P75: at(0.75)}
}
