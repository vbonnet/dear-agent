package override

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/vbonnet/dear-agent/internal/fileutil"
)

// auditEntry is one JSON line in the override audit log.
type auditEntry struct {
	Timestamp string `json:"timestamp"`
	Tool      string `json:"tool"`
	Flag      string `json:"flag"`
	Gate      string `json:"gate"`
	Risk      string `json:"risk"`
	Reason    string `json:"reason"`
	Judge     string `json:"judge"`
	Allowed   bool   `json:"allowed"`
	Verdict   string `json:"verdict,omitempty"`
	Caller    string `json:"caller"`
	PID       int    `json:"pid"`
	CWD       string `json:"cwd,omitempty"`
}

// appendAudit writes a single JSON line to the override audit log. Failures are
// swallowed: an audit-log problem must never block (or silently allow) the
// gate decision — the decision is already made by the time we record it.
func appendAudit(e auditEntry) {
	e = completeAuditEntry(e)

	dir := auditDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "override-audit.jsonl"),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()

	b, err := marshalAuditEntry(e)
	if err != nil {
		return
	}
	// Take the same lock as appendAuditDurable. A durable append that fails
	// rolls the file back to the size it saw under that lock; an ordinary
	// record written meanwhile without the lock would be truncated with it.
	// Recording stays best effort: if the lock can't be had in time, or the
	// platform has none (where no durable writer exists to race), write anyway.
	ctx, cancel := context.WithTimeout(context.Background(), ordinaryAuditLockWait)
	defer cancel()
	if err := lockAuditFile(ctx, f); err != nil {
		ordinaryAppendsWithoutLock.Add(1)
	}
	_, _ = f.Write(b)
}

// ordinaryAppendsWithoutLock counts ordinary appends that wrote without the
// audit lock (lock timeout, or a platform without it). Tests use it to tell a
// serialized append from one that only happened to win the race.
var ordinaryAppendsWithoutLock atomic.Int64

// ordinaryAuditLockWait bounds how long an ordinary audit append waits behind
// a durable one before writing anyway.
const ordinaryAuditLockWait = 2 * time.Second

// appendAuditDurable persists one complete audit entry before a safety-critical
// override may proceed. It serializes writers, tightens existing permissions,
// syncs the file, and syncs every directory entry needed to reach it.
func appendAuditDurable(ctx context.Context, e auditEntry) error {
	e = completeAuditEntry(e)
	b, err := marshalAuditEntry(e)
	if err != nil {
		return fmt.Errorf("marshal override audit entry: %w", err)
	}

	dir, private := auditDirLocation()
	if err := mkdirAuditDirDurable(dir, private); err != nil {
		return err
	}
	path := filepath.Join(dir, "override-audit.jsonl")
	f, created, err := openDurableAuditFile(path)
	if err != nil {
		return err
	}
	openedInfo, err := persistAuditEntry(ctx, f, b)
	if err != nil {
		return err
	}
	return verifyPersistedAudit(path, dir, created, openedInfo)
}

// auditWrite, auditDirSync and auditMkdirAll are seams for fault-injection tests.
var (
	auditWrite    = func(f *os.File, b []byte) (int, error) { return f.Write(b) }
	auditDirSync  = fileutil.SyncDir
	auditMkdirAll = fileutil.MkdirAllDurable
)

// persistAuditEntry appends b under an exclusive advisory lock. Closing the
// file releases the lock, so every return path drops it via the deferred or
// explicit Close.
func persistAuditEntry(ctx context.Context, f *os.File, b []byte) (os.FileInfo, error) {
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return nil, fmt.Errorf("secure override audit file: %w", err)
	}
	if err := lockAuditFile(ctx, f); err != nil {
		return nil, fmt.Errorf("lock override audit file: %w", err)
	}
	openedInfo, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect opened override audit file: %w", err)
	}
	separator, err := auditTailSeparator(f, openedInfo)
	if err != nil {
		return nil, err
	}
	record := make([]byte, 0, len(separator)+len(b))
	record = append(record, separator...)
	record = append(record, b...)
	written, err := auditWrite(f, record)
	if err == nil && written != len(record) {
		err = io.ErrShortWrite
	}
	if err != nil {
		// Remove any partial tail while the lock is still held; otherwise the
		// next record would be glued to unterminated JSON and lost to readers.
		if truncErr := f.Truncate(openedInfo.Size()); truncErr != nil {
			err = errors.Join(err, fmt.Errorf("roll back partial override audit entry: %w", truncErr))
		}
		return nil, fmt.Errorf("append override audit entry: %w", err)
	}
	if err := f.Sync(); err != nil {
		return nil, fmt.Errorf("sync override audit file: %w", err)
	}
	closed = true
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("close override audit file: %w", err)
	}
	return openedInfo, nil
}

// auditTailSeparator returns a newline when the file does not already end
// with one. An earlier best-effort append can leave unterminated JSON, for
// example when the disk filled; readers split on newlines and skip lines that
// do not parse, so starting the durable record on a fresh line keeps it
// readable instead of gluing it to that fragment. The fragment itself is kept
// as evidence. The caller holds the audit lock.
func auditTailSeparator(f *os.File, openedInfo os.FileInfo) ([]byte, error) {
	if openedInfo.Size() == 0 {
		return nil, nil
	}
	r, err := os.Open(f.Name())
	if err != nil {
		return nil, fmt.Errorf("read override audit tail: %w", err)
	}
	defer func() { _ = r.Close() }()
	readInfo, err := r.Stat()
	if err != nil {
		return nil, fmt.Errorf("read override audit tail: %w", err)
	}
	if !os.SameFile(openedInfo, readInfo) {
		return nil, errors.New("override audit path changed while its tail was read")
	}
	last := make([]byte, 1)
	if _, err := r.ReadAt(last, openedInfo.Size()-1); err != nil {
		return nil, fmt.Errorf("read override audit tail: %w", err)
	}
	if last[0] == '\n' {
		return nil, nil
	}
	return []byte("\n"), nil
}

func verifyPersistedAudit(path, dir string, created bool, openedInfo os.FileInfo) error {
	currentInfo, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("verify override audit path: %w", err)
	}
	if !currentInfo.Mode().IsRegular() || !os.SameFile(openedInfo, currentInfo) {
		return errors.New("override audit path changed while the entry was persisted")
	}
	// A newly created name needs the directory sync; syncing unconditionally also
	// persists the tightened directory and file mode metadata on existing paths.
	if err := auditDirSync(dir); err != nil {
		return fmt.Errorf("sync override audit directory (created=%t): %w", created, err)
	}
	return nil
}

func completeAuditEntry(e auditEntry) auditEntry {
	e.Timestamp = time.Now().UTC().Format(time.RFC3339)
	e.PID = os.Getpid()
	e.Caller = filepath.Base(os.Args[0])
	if cwd, err := os.Getwd(); err == nil {
		e.CWD = cwd
	}

	return e
}

func marshalAuditEntry(e auditEntry) ([]byte, error) {
	b, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	// Append the newline to the marshalled bytes and write in a single
	// f.Write call. A lone Write on an O_APPEND file is atomic for payloads
	// under PIPE_BUF (4KB) on POSIX, so concurrent agents cannot interleave
	// partial lines into the JSONL log. fmt.Fprintln would issue two writes.
	b = append(b, '\n')
	return b, nil
}

// mkdirAuditDirDurable creates dir owner-only and persists the directory entry
// of every path component. fileutil.MkdirAllDurable owns the ancestry: it
// resolves relative paths and symlinks, and syncs the whole chain on every
// call, because a previous attempt may have created components and then
// failed before syncing their parents. This function adds what is specific
// to the audit log: private marks a fallback beneath a shared temporary
// directory, which must be a real directory owned by the current user before
// its mode is changed, and the tightened mode itself is synced.
func mkdirAuditDirDurable(dir string, private bool) error {
	clean := filepath.Clean(dir)
	if err := auditMkdirAll(clean, 0o700); err != nil {
		return fmt.Errorf("create override audit directory: %w", err)
	}
	if private {
		info, err := os.Lstat(clean)
		if err != nil {
			return fmt.Errorf("inspect override audit directory: %w", err)
		}
		if !info.IsDir() || !ownedByCurrentUser(info) {
			return fmt.Errorf("override audit directory %s is not a directory owned by the current user", clean)
		}
	}
	// #nosec G302 -- directories require execute bits; 0700 is owner-only.
	if err := os.Chmod(clean, 0o700); err != nil {
		return fmt.Errorf("secure override audit directory: %w", err)
	}
	if err := auditDirSync(clean); err != nil {
		return fmt.Errorf("persist override audit directory permissions: %w", err)
	}
	return nil
}

func openDurableAuditFile(path string) (*os.File, bool, error) {
	for range 3 {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			f, openErr := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0o600)
			if errors.Is(openErr, os.ErrExist) {
				continue
			}
			if openErr != nil {
				return nil, false, fmt.Errorf("create override audit file: %w", openErr)
			}
			return f, true, nil
		}
		if err != nil {
			return nil, false, fmt.Errorf("inspect override audit file: %w", err)
		}
		if !info.Mode().IsRegular() {
			return nil, false, fmt.Errorf("override audit path %s is not a regular file", path)
		}
		f, openErr := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if openErr != nil {
			return nil, false, fmt.Errorf("open override audit file: %w", openErr)
		}
		openedInfo, statErr := f.Stat()
		if statErr != nil {
			_ = f.Close()
			return nil, false, fmt.Errorf("inspect opened override audit file: %w", statErr)
		}
		if !os.SameFile(info, openedInfo) {
			_ = f.Close()
			continue
		}
		return f, false, nil
	}
	return nil, false, errors.New("override audit path changed repeatedly while opening")
}

// auditDir returns the directory holding the override audit log. It mirrors
// safe-merge's location (~/.local/state/dear-agent). Overridable via
// OVERRIDE_AUDIT_DIR for tests and sandboxed runs.
func auditDir() string {
	dir, _ := auditDirLocation()
	return dir
}

// auditDirLocation is auditDir plus whether the result is the per-user
// fallback beneath the shared temporary directory. That fallback is a
// dedicated child so durable auditing never changes the mode of the shared
// temporary directory itself.
func auditDirLocation() (string, bool) {
	if d := os.Getenv("OVERRIDE_AUDIT_DIR"); d != "" {
		return d, false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), fmt.Sprintf("dear-agent-override-audit-%d", os.Geteuid())), true
	}
	return filepath.Join(home, ".local", "state", "dear-agent"), false
}
