package diskledger

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Op names the two halves of a ledger entry.
type Op string

const (
	// OpOpen records that a run took ownership of a path, with its usage at
	// that moment as the baseline.
	OpOpen Op = "disk_run_opened"
	// OpClose records that a run ended, with the usage still present. Whatever
	// remains is charged to the run as leaked.
	OpClose Op = "disk_run_closed"
	// OpLeak records a leak found by reconciliation rather than by a close:
	// the owning session is gone but the bytes are not.
	OpLeak Op = "disk_run_leaked"
)

// Kind classifies what sort of disk a run allocated. Grouping leaks by kind is
// what turns "the host is losing disk" into "sandbox teardown is the leak".
type Kind string

const (
	// KindSandbox is a per-session sandbox directory (APFS clone).
	KindSandbox Kind = "sandbox"
	// KindWorktree is a git worktree provisioned for a run.
	KindWorktree Kind = "worktree"
	// KindCache is a build or lint cache.
	KindCache Kind = "cache"
	// KindScratch is per-run temporary space (TMPDIR, preflight run dirs).
	KindScratch Kind = "scratch"
	// KindLog is an append-only log or transcript.
	KindLog Kind = "log"
)

// Run identifies one unit of disk ownership.
type Run struct {
	// RunID is unique per allocation. Reusing one across paths would make the
	// close ambiguous.
	RunID string `json:"run_id"`
	// Owner is the session/agent the bytes are charged to. Reconciliation asks
	// whether THIS is still alive.
	Owner string `json:"owner"`
	Kind  Kind   `json:"kind"`
	Path  string `json:"path"`
}

// Record is one line of the ledger.
type Record struct {
	Op    Op        `json:"op"`
	At    time.Time `json:"at"`
	RunID string    `json:"run_id"`
	Owner string    `json:"owner,omitempty"`
	Kind  Kind      `json:"kind,omitempty"`
	Path  string    `json:"path,omitempty"`
	Usage Usage     `json:"usage"`
	// LeakedBytes is positive growth in referenced blocks since the run opened.
	// Zero is the healthy case and is written explicitly: a reader that can
	// only see leaks cannot tell "nothing leaked" from "nothing ran", and that
	// ambiguity is what let a silent GC look healthy for weeks.
	LeakedBytes int64 `json:"leaked_bytes"`
	// BaselineBytes is what the path measured at open, so a reader can tell a
	// run that grew a shared cache from one that never cleaned its own.
	BaselineBytes int64 `json:"baseline_bytes,omitempty"`
}

// Ledger appends run records to a JSONL file.
//
// It keeps the open baselines in memory as well as on disk: the in-memory map
// serves Close within a process, and the on-disk log is what a Close from a
// different process (an agent session commonly outlives the command that
// opened it) and Reconcile after a crash fall back to.
type Ledger struct {
	path string

	mu   sync.Mutex
	open map[string]Record

	// wmu serializes appends from this process so two records can never
	// interleave on one line, independent of the OS's O_APPEND guarantees.
	wmu sync.Mutex
}

// DefaultPath returns ~/.agm/logs/diskledger.jsonl.
func DefaultPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".agm", "logs", "diskledger.jsonl"), nil
}

// New creates a Ledger writing to path, creating the parent directory.
func New(path string) (*Ledger, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create ledger dir: %w", err)
	}
	return &Ledger{path: path, open: make(map[string]Record)}, nil
}

// NewDefault creates a Ledger at DefaultPath.
func NewDefault() (*Ledger, error) {
	p, err := DefaultPath()
	if err != nil {
		return nil, err
	}
	return New(p)
}

// Path returns the ledger file path.
func (l *Ledger) Path() string { return l.path }

// Open measures run.Path and records it as the run's baseline.
func (l *Ledger) Open(run Run) error {
	if run.RunID == "" {
		return fmt.Errorf("diskledger: RunID is required")
	}
	u, err := Measure(run.Path)
	if err != nil {
		// Record the attempt even when measurement degraded, so a run is never
		// invisible to reconciliation just because its baseline was unreadable.
		u.Partial = true
	}
	rec := Record{
		Op: OpOpen, At: time.Now(), RunID: run.RunID, Owner: run.Owner,
		Kind: run.Kind, Path: run.Path, Usage: u,
		BaselineBytes: u.AllocatedBytes,
	}
	// Durable first: a run becomes closable only once its open record is on
	// disk, so a concurrent Close can never write its close line ahead of the
	// open line, and a failed write leaves no phantom in-memory entry.
	if err := l.append(rec); err != nil {
		return err
	}
	l.mu.Lock()
	l.open[run.RunID] = rec
	l.mu.Unlock()
	return nil
}

// Close charges only growth above the run's opening measurement.
//
// The baseline comes from this process's memory when the run was opened here,
// and otherwise from the durable open record, so a run opened by one process
// can be closed by another.
func (l *Ledger) Close(runID string) error {
	l.mu.Lock()
	base, ok := l.open[runID]
	if ok {
		delete(l.open, runID)
	}
	l.mu.Unlock()
	if !ok {
		var err error
		if base, ok, err = l.persistedOpen(runID); err != nil {
			return err
		}
	}
	if !ok {
		return fmt.Errorf("diskledger: close of unknown run %q", runID)
	}

	u, err := Measure(base.Path)
	if err != nil {
		u.Partial = true
	}
	if err := l.append(Record{
		Op: OpClose, At: time.Now(), RunID: base.RunID, Owner: base.Owner,
		Kind: base.Kind, Path: base.Path, Usage: u,
		LeakedBytes:   max(u.AllocatedBytes-base.BaselineBytes, 0),
		BaselineBytes: base.BaselineBytes,
	}); err != nil {
		// The close is not durable, so the run is still open: keep it
		// closable so the caller can retry (disk-full is the realistic cause
		// here) instead of getting "unknown run" against a ledger that still
		// shows it open.
		l.mu.Lock()
		if _, reopened := l.open[runID]; !reopened {
			l.open[runID] = base
		}
		l.mu.Unlock()
		return err
	}
	return nil
}

// persistedOpen returns the still-open durable record for runID, if any.
func (l *Ledger) persistedOpen(runID string) (Record, bool, error) {
	recs, err := ReadRecords(l.path)
	if err != nil {
		return Record{}, false, fmt.Errorf("read ledger: %w", err)
	}
	for _, r := range OpenEntries(recs) {
		if r.RunID == runID {
			return r, true, nil
		}
	}
	return Record{}, false, nil
}

// LogLeak appends a reconciliation-discovered leak.
func (l *Ledger) LogLeak(rec Record) error {
	rec.Op = OpLeak
	if rec.At.IsZero() {
		rec.At = time.Now()
	}
	return l.append(rec)
}

func (l *Ledger) append(rec Record) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("marshal ledger record: %w", err)
	}
	l.wmu.Lock()
	defer l.wmu.Unlock()
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open ledger: %w", err)
	}
	if _, err := f.Write(append(data, '\n')); err != nil {
		_ = f.Close() // the write error is the one worth reporting
		return fmt.Errorf("write ledger: %w", err)
	}
	// Close can surface a deferred write error (NFS, quota); a record that
	// did not reach the file must not be reported as written.
	if err := f.Close(); err != nil {
		return fmt.Errorf("close ledger: %w", err)
	}
	return nil
}

// ReadRecords parses a ledger file. A malformed line is skipped rather than
// failing the whole read, so one bad append cannot blind the reconciler.
func ReadRecords(path string) ([]Record, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	// A torn append (a crash mid-write) leaves a fragment, and later runs keep
	// appending after it, so the fragment can sit mid-file. Parse line by line
	// and skip only the bad line: stopping at it would drop every open and
	// close written afterwards, and refusing the whole file would blind the
	// reconciler to the history it needs after a crash.
	var out []Record
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var r Record
		if json.Unmarshal(line, &r) != nil {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

// OpenEntries returns the open records that were never closed, newest wins.
func OpenEntries(recs []Record) []Record {
	state := make(map[string]Record)
	for _, r := range recs {
		switch r.Op {
		case OpOpen:
			state[r.RunID] = r
		case OpClose, OpLeak:
			delete(state, r.RunID)
		}
	}
	out := make([]Record, 0, len(state))
	for _, r := range state {
		out = append(out, r)
	}
	return out
}

// AliveFunc returns false only for owners confirmed to have stopped.
type AliveFunc func(owner string) bool

// Reconcile finds entries whose owner is gone but whose bytes are not.
//
// grace protects runs that are merely slow: an entry younger than grace is
// never charged, because a reaper that cannot tell "still working" from
// "leaked" is the reaper that deletes live work.
func Reconcile(open []Record, alive AliveFunc, grace time.Duration) []Record {
	now := time.Now()
	var leaks []Record
	for _, r := range open {
		if now.Sub(r.At) < grace {
			continue
		}
		u, err := Measure(r.Path)
		if err != nil {
			u.Partial = true
		}
		growth := max(u.AllocatedBytes-r.BaselineBytes, 0)
		if u.Missing || (growth == 0 && !u.Partial) {
			// Nothing remains beyond the baseline, even though the run never closed.
			// A zero from a failed or partial walk is NOT that: it means the
			// size is unknown, and dropping it would let an unreadable leaked
			// tree vanish from every report. It is kept, marked Partial.
			continue
		}
		if alive == nil || alive(r.Owner) {
			continue
		}
		leaks = append(leaks, Record{
			Op: OpLeak, At: now, RunID: r.RunID, Owner: r.Owner, Kind: r.Kind,
			Path: r.Path, Usage: u, LeakedBytes: growth,
			BaselineBytes: r.BaselineBytes,
		})
	}
	return leaks
}

// ClosedLeaks re-measures runs whose close record charged them leaked bytes.
//
// Reconcile only sees runs that never closed. A run that closed normally while
// leaving bytes behind is the common leak, and its close record is the only
// evidence; without this a report built from open entries alone shows it as
// healthy. The path is re-measured rather than trusting the old close record,
// so a leak that was cleaned up afterwards stops being reported, and only
// growth beyond the run's baseline is charged, so a run that opened on a
// pre-populated path is not blamed for what was already there. A close is
// superseded by any later open of the same path: those bytes now belong to
// the newer run's accounting.
func ClosedLeaks(recs []Record) []Record {
	type closed struct {
		rec Record
		idx int
	}
	lastOpen := make(map[string]int) // path -> index of the newest open
	latest := make(map[string]closed)
	for i, r := range recs {
		switch r.Op {
		case OpOpen:
			lastOpen[r.Path] = i
			delete(latest, r.RunID)
		case OpClose:
			latest[r.RunID] = closed{rec: r, idx: i}
		case OpLeak:
			delete(latest, r.RunID)
		}
	}

	now := time.Now()
	var leaks []Record
	for _, c := range latest {
		if i, ok := lastOpen[c.rec.Path]; ok && i > c.idx {
			continue
		}
		if leak, ok := remeasureClosed(c.rec, now); ok {
			leaks = append(leaks, leak)
		}
	}
	slices.SortFunc(leaks, func(a, b Record) int { return cmp.Compare(a.RunID, b.RunID) })
	return leaks
}

// remeasureClosed returns the leak still attributable to a close record, if
// any. A failed or partial walk is kept (marked Partial) rather than read as
// "nothing left", for the same reason Reconcile keeps it.
func remeasureClosed(r Record, now time.Time) (Record, bool) {
	if r.LeakedBytes <= 0 && !r.Usage.Partial {
		return Record{}, false
	}
	u, err := Measure(r.Path)
	if err != nil {
		u.Partial = true
	}
	if u.Missing {
		return Record{}, false
	}
	leaked := max(u.AllocatedBytes-r.BaselineBytes, 0)
	if leaked == 0 && !u.Partial {
		return Record{}, false
	}
	return Record{
		Op: OpLeak, At: now, RunID: r.RunID, Owner: r.Owner, Kind: r.Kind,
		Path: r.Path, Usage: u, LeakedBytes: leaked,
		BaselineBytes: r.BaselineBytes,
	}, true
}
