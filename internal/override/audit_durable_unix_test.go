//go:build unix

package override

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func durableTestEntry() auditEntry {
	return auditEntry{
		Tool: "agm send-compact", Flag: "--force", Gate: "anti-loop guard",
		Risk: string(RiskP0), Reason: "host recovery requires one governed compaction",
		Judge: "allow-all", Allowed: true,
	}
}

func TestAppendAuditDurableRollsBackPartialAppend(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "audit")
	t.Setenv("OVERRIDE_AUDIT_DIR", dir)
	ctx := context.Background()
	if err := appendAuditDurable(ctx, durableTestEntry()); err != nil {
		t.Fatalf("first appendAuditDurable() error = %v", err)
	}
	path := filepath.Join(dir, "override-audit.jsonl")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	writeErr := errors.New("no space left on device")
	original := auditWrite
	auditWrite = func(f *os.File, b []byte) (int, error) {
		n, err := f.Write(b[:len(b)/2])
		if err != nil {
			return n, err
		}
		return n, writeErr
	}
	err = appendAuditDurable(ctx, durableTestEntry())
	auditWrite = original
	if !errors.Is(err, writeErr) {
		t.Fatalf("partial appendAuditDurable() error = %v, want %v", err, writeErr)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("partial append left %q after the last complete record", strings.TrimPrefix(string(after), string(before)))
	}

	auditWrite = func(f *os.File, b []byte) (int, error) { return f.Write(b[:len(b)-3]) }
	err = appendAuditDurable(ctx, durableTestEntry())
	auditWrite = original
	if err == nil {
		t.Fatal("short appendAuditDurable() error = nil, want short write")
	}
	after, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("short append left %q after the last complete record", strings.TrimPrefix(string(after), string(before)))
	}
}

func TestAppendAuditDurableStartsAfterIncompleteTail(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "audit")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "override-audit.jsonl")
	const fragment = `{"tool":"agm send-compact","allowed":tr`
	if err := os.WriteFile(path, []byte(fragment), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OVERRIDE_AUDIT_DIR", dir)

	if err := appendAuditDurable(context.Background(), durableTestEntry()); err != nil {
		t.Fatalf("appendAuditDurable() error = %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 2 || lines[0] != fragment {
		t.Fatalf("audit lines = %q, want the fragment kept on its own line before the record", lines)
	}
	var entry auditEntry
	if err := json.Unmarshal([]byte(lines[1]), &entry); err != nil {
		t.Fatalf("durable record is not a complete JSON line after an incomplete tail: %v", err)
	}
	if !entry.Allowed || entry.Reason != durableTestEntry().Reason {
		t.Fatalf("durable record = %+v", entry)
	}
}

func TestAppendAuditDurableLockWaitHonorsContext(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "audit")
	t.Setenv("OVERRIDE_AUDIT_DIR", dir)
	if err := appendAuditDurable(context.Background(), durableTestEntry()); err != nil {
		t.Fatalf("seed appendAuditDurable() error = %v", err)
	}
	holder, err := os.OpenFile(filepath.Join(dir, "override-audit.jsonl"), os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- appendAuditDurable(ctx, durableTestEntry()) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("appendAuditDurable() under a held lock error = %v, want deadline exceeded", err)
		}
	case <-time.After(5 * time.Second):
		_ = syscall.Flock(int(holder.Fd()), syscall.LOCK_UN)
		<-done
		t.Fatal("appendAuditDurable() ignored context cancellation while waiting for the audit lock")
	}
}

// The ancestry itself is fileutil.MkdirAllDurable's (tested there, relative
// paths and symlinks included); the audit log must route through it and then
// persist the directory's own tightened mode.
func TestMkdirAuditDirDurableDelegatesAncestryAndSyncsDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	var created, synced []string
	originalMkdir, originalSync := auditMkdirAll, auditDirSync
	auditMkdirAll = func(path string, perm os.FileMode) error {
		created = append(created, path)
		return originalMkdir(path, perm)
	}
	auditDirSync = func(path string) error {
		synced = append(synced, path)
		return nil
	}
	defer func() { auditMkdirAll, auditDirSync = originalMkdir, originalSync }()

	if err := mkdirAuditDirDurable(dir, false); err != nil {
		t.Fatalf("mkdirAuditDirDurable() error = %v", err)
	}
	if !slices.Equal(created, []string{dir}) {
		t.Fatalf("durable mkdir calls = %v, want [%s]", created, dir)
	}
	if !slices.Contains(synced, dir) {
		t.Fatalf("synced directories = %v, want %s synced for its mode", synced, dir)
	}
}

func TestMkdirAuditDirDurableReportsAncestryFailure(t *testing.T) {
	wantErr := errors.New("ancestry sync failed")
	original := auditMkdirAll
	auditMkdirAll = func(string, os.FileMode) error { return wantErr }
	defer func() { auditMkdirAll = original }()

	err := mkdirAuditDirDurable(filepath.Join(t.TempDir(), "a"), false)
	if !errors.Is(err, wantErr) {
		t.Fatalf("mkdirAuditDirDurable() error = %v, want the ancestry failure", err)
	}
}

func TestAuditDirFallbackDoesNotChmodSharedTempDir(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "shared-tmp")
	if err := os.Mkdir(tmp, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tmp, 0o777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	t.Setenv("HOME", "")
	t.Setenv("OVERRIDE_AUDIT_DIR", "")

	dir, private := auditDirLocation()
	if !private || filepath.Dir(dir) != tmp {
		t.Fatalf("auditDirLocation() = %q, %t; want a private child of %s", dir, private, tmp)
	}
	if err := appendAuditDurable(context.Background(), durableTestEntry()); err != nil {
		t.Fatalf("appendAuditDurable() error = %v", err)
	}
	info, err := os.Stat(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode() & (os.ModePerm | os.ModeSticky); got != 0o777|os.ModeSticky {
		t.Fatalf("shared temp dir mode = %v, want sticky 0777 preserved", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "override-audit.jsonl")); err != nil {
		t.Fatalf("audit record not written beneath private fallback: %v", err)
	}
}

func TestAuditDirFallbackRejectsSymlinkedPrivateDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("HOME", "")
	t.Setenv("OVERRIDE_AUDIT_DIR", "")
	target := t.TempDir()
	if err := os.Chmod(target, 0o755); err != nil {
		t.Fatal(err)
	}
	dir, _ := auditDirLocation()
	if err := os.Symlink(target, dir); err != nil {
		t.Fatal(err)
	}

	if err := appendAuditDurable(context.Background(), durableTestEntry()); err == nil {
		t.Fatal("appendAuditDurable() through a planted symlink error = nil, want refusal")
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o755 {
		t.Fatalf("symlink target mode = %o, want 755 untouched", got)
	}
}

// An ordinary audit record written while a durable append holds the lock must
// survive that append's failure and rollback.
func TestFailedDurableRollbackKeepsConcurrentOrdinaryRecord(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("OVERRIDE_AUDIT_DIR", dir)
	ordinary := durableTestEntry()
	ordinary.Reason = "ordinary record written during a durable append"
	done := make(chan struct{})
	before := ordinaryAppendsWithoutLock.Load()

	original := auditWrite
	auditWrite = func(*os.File, []byte) (int, error) {
		go func() {
			defer close(done)
			appendAudit(ordinary)
		}()
		// Give the ordinary writer time to reach the file; with the lock it
		// waits here instead of landing in the range about to be rolled back.
		time.Sleep(100 * time.Millisecond)
		return 0, errors.New("injected durable write failure")
	}
	defer func() { auditWrite = original }()

	if err := appendAuditDurable(context.Background(), durableTestEntry()); err == nil {
		t.Fatal("appendAuditDurable() succeeded, want the injected failure")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ordinary audit append never finished")
	}
	data, err := os.ReadFile(filepath.Join(dir, "override-audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), ordinary.Reason) {
		t.Fatalf("audit log = %q, want the ordinary record kept after the rollback", data)
	}
	if n := ordinaryAppendsWithoutLock.Load(); n != before {
		t.Fatalf("ordinary append wrote without the lock (%d times), want it serialized", n-before)
	}
}

func TestRequireAuditedPersistsOwnerOnlyRecord(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "audit")
	t.Setenv("OVERRIDE_AUDIT_DIR", dir)
	g := Guard{
		Tool: "agm send-compact", Flag: "--force", Gate: "anti-loop guard", Risk: RiskP0,
		Judge: allowAllJudge{},
	}
	if err := RequireAudited(context.Background(), g, "host recovery requires one governed compaction"); err != nil {
		t.Fatalf("RequireAudited() error = %v", err)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("audit directory mode = %o, want 700", got)
	}
	path := filepath.Join(dir, "override-audit.jsonl")
	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("audit file mode = %o, want 600", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var entry auditEntry
	if err := json.Unmarshal(bytes.TrimSpace(data), &entry); err != nil {
		t.Fatalf("decode durable audit: %v", err)
	}
	if !entry.Allowed || entry.Reason != "host recovery requires one governed compaction" || entry.Timestamp == "" {
		t.Fatalf("durable audit entry = %+v", entry)
	}
}

func TestRequireAuditedTightensExistingAuditPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "audit")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "override-audit.jsonl")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OVERRIDE_AUDIT_DIR", dir)

	g := Guard{
		Tool: "agm send-compact", Flag: "--force", Gate: "anti-loop guard", Risk: RiskP0,
		Judge: allowAllJudge{},
	}
	if err := RequireAudited(context.Background(), g, "host recovery requires one governed compaction"); err != nil {
		t.Fatalf("RequireAudited() error = %v", err)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("audit directory mode = %o, want 700", got)
	}
	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("audit file mode = %o, want 600", got)
	}
}
