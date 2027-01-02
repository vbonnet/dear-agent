package diskledger

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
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
	BaselineBytes   int64 `json:"baseline_bytes,omitempty"`
	BaselinePartial bool  `json:"baseline_partial,omitempty"`
}

// Ledger appends run records to a JSONL file.
//
// Cooperating writers use the same durable history for every transition.
type Ledger struct {
	path     string
	syncFile func(*os.File) error
}

// ResolvePath makes a ledger, run or report path absolute. Resolve through
// the last ".." before cleaning, since a parent may be a symlink. Leave the
// final name alone so a missing output or a symlink at the leaf stays intact.
func ResolvePath(path string) (string, error) {
	parts := strings.Split(filepath.ToSlash(path), "/")
	for i, part := range slices.Backward(parts) {
		if part != ".." {
			continue
		}
		parent, err := filepath.EvalSymlinks(filepath.FromSlash(strings.Join(parts[:i+1], "/")))
		if err != nil {
			return "", err
		}
		path = filepath.Join(parent, filepath.FromSlash(strings.Join(parts[i+1:], "/")))
		break
	}
	return filepath.Abs(path)
}

// DefaultPath returns ~/.agm/logs/diskledger.jsonl.
func DefaultPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".agm", "logs", "diskledger.jsonl"), nil
}

// ResolveFilePath validates the file name before path cleaning can turn a
// directory spelling into an existing ledger or report.
func ResolveFilePath(path string) (string, error) {
	if _, name := filepath.Split(path); name == "" || name == "." || name == ".." {
		return "", fmt.Errorf("diskledger: expected a file name in %q", path)
	}
	return ResolvePath(path)
}

// New creates a Ledger writing to path, creating the parent directory.
func New(path string) (*Ledger, error) {
	path, err := ResolveFilePath(path)
	if err != nil {
		return nil, fmt.Errorf("resolve ledger path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create ledger dir: %w", err)
	}
	return &Ledger{path: path, syncFile: (*os.File).Sync}, nil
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
	if run.Path == "" {
		return fmt.Errorf("diskledger: run path is required")
	}
	path, err := ResolvePath(run.Path)
	if err != nil {
		return fmt.Errorf("resolve run path: %w", err)
	}
	u, err := Measure(path)
	if err != nil {
		// Record the attempt even when measurement degraded, so a run is never
		// invisible to reconciliation just because its baseline was unreadable.
		u.Partial = true
	}
	rec := Record{
		Op: OpOpen, At: time.Now(), RunID: run.RunID, Owner: run.Owner,
		Kind: run.Kind, Path: path, Usage: u,
		BaselineBytes: u.AllocatedBytes,
	}
	// The on-disk transition is authoritative across all writers.
	return l.append(rec)
}

// Close measures outside the writer lock. The append checks that the durable
// baseline is still current, including when a second process closes first.
func (l *Ledger) Close(runID string) error {
	f, err := openSnapshot(l.path)
	if err != nil {
		return fmt.Errorf("read ledger: %w", err)
	}
	base, _, err := lastRun(f, runID)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	if base.Op != OpOpen {
		return fmt.Errorf("diskledger: close of unknown run %q", runID)
	}
	u, err := Measure(base.Path)
	if err != nil {
		return fmt.Errorf("measure closing run %q: %w", runID, err)
	}
	if u.Partial {
		return fmt.Errorf("diskledger: incomplete closing measurement for %q", runID)
	}
	u, growth := measuredGrowth(base, u)
	return l.append(Record{
		Op: OpClose, At: time.Now(), RunID: base.RunID, Owner: base.Owner,
		Kind: base.Kind, Path: base.Path, Usage: u, LeakedBytes: growth,
		BaselineBytes: base.BaselineBytes, BaselinePartial: base.Usage.Partial,
	})
}

// Never subtract an unreadable opening measurement as though it were zero.
// An unreadable current measurement can be retried on the next report.
func measureGrowth(base Record) (Usage, int64) {
	u, err := Measure(base.Path)
	u.Partial = u.Partial || err != nil
	return measuredGrowth(base, u)
}

func measuredGrowth(base Record, u Usage) (Usage, int64) {
	if u.Missing {
		return u, 0
	}
	u.Partial = u.Partial || base.BaselinePartial || (base.Op == OpOpen && base.Usage.Partial)
	if u.Partial {
		return u, 0
	}
	return u, max(u.AllocatedBytes-base.BaselineBytes, 0)
}

// LogLeak appends a reconciliation-discovered leak.
func (l *Ledger) LogLeak(rec Record) error {
	rec.Op = OpLeak
	if rec.At.IsZero() {
		rec.At = time.Now()
	}
	return l.append(rec)
}

// lastRun keeps memory bounded by a single line even for long-lived logs.
// A torn tail needs a separator before the next append or it will swallow it.
func lastRun(f *os.File, id string) (last Record, needsNewline bool, err error) {
	reader := bufio.NewReader(f)
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			var rec Record
			if json.Unmarshal(line, &rec) == nil && rec.RunID == id {
				last = rec
			}
			needsNewline = line[len(line)-1] != '\n'
		}
		if errors.Is(readErr, io.EOF) {
			return last, needsNewline, nil
		}
		if readErr != nil {
			return Record{}, false, readErr
		}
	}
}

func (l *Ledger) append(rec Record) (err error) {
	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("marshal ledger record: %w", err)
	}
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("open ledger: %w", err)
	}
	// Closing this descriptor releases the advisory lock, even on an error.
	defer func() { err = errors.Join(err, f.Close()) }()
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX); err != nil {
		return fmt.Errorf("lock ledger: %w", err)
	}
	last, separator, err := lastRun(f, rec.RunID)
	if err != nil {
		return fmt.Errorf("read ledger: %w", err)
	}
	if rec.Op == OpOpen && last.Op != "" {
		return fmt.Errorf("diskledger: duplicate run %q", rec.RunID)
	}
	if (rec.Op == OpClose || rec.Op == OpLeak) && last.Op != OpOpen {
		return fmt.Errorf("diskledger: close of unknown run %q", rec.RunID)
	}
	if separator {
		data = append([]byte{'\n'}, data...)
	}
	return l.commitLine(f, append(data, '\n'))
}

// Keep the exclusive lock until the record is durable or its bytes have
// been rolled back. A delayed disk error can arrive after a complete write.
func (l *Ledger) commitLine(f *os.File, line []byte) error {
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	if _, err = f.Write(line); err == nil {
		err = l.syncFile(f)
	}
	if err == nil {
		return nil
	}
	failure := fmt.Errorf("commit ledger record: %w", err)
	if rollback := f.Truncate(end); rollback != nil {
		return errors.Join(failure, fmt.Errorf("rollback failed, ledger state uncertain: %w", rollback))
	}
	return errors.Join(failure, f.Sync())
}

// Readers must never observe an append which a cooperating writer is
// about to roll back after a failed sync. Close releases the shared lock.
func openSnapshot(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_SH); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}

// ReadRecords parses a ledger file. A malformed line is skipped rather than
// failing the whole read, so one bad append cannot blind the reconciler.
func ReadRecords(path string) ([]Record, error) {
	path, err := ResolveFilePath(path)
	if err != nil {
		return nil, fmt.Errorf("resolve ledger path: %w", err)
	}
	f, err := openSnapshot(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	data, err := io.ReadAll(f)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return nil, errors.Join(err, closeErr)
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
		u, growth := measureGrowth(r)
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
			BaselineBytes: r.BaselineBytes, BaselinePartial: r.Usage.Partial || r.BaselinePartial,
		})
	}
	return leaks
}

// ClosedLeaks re-measures closed runs and persisted reconciliation findings.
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
		case OpClose, OpLeak:
			latest[r.RunID] = closed{rec: r, idx: i}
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
	u, leaked := measureGrowth(r)
	if u.Missing {
		return Record{}, false
	}
	if leaked == 0 && !u.Partial {
		return Record{}, false
	}
	return Record{
		Op: OpLeak, At: now, RunID: r.RunID, Owner: r.Owner, Kind: r.Kind,
		Path: r.Path, Usage: u, LeakedBytes: leaked,
		BaselineBytes: r.BaselineBytes, BaselinePartial: r.BaselinePartial,
	}, true
}
