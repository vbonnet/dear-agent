//go:build unix

package override

import (
	"context"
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

func TestMkdirAuditDirDurableResyncsExistingAncestry(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var synced []string
	original := auditDirSync
	auditDirSync = func(path string) error {
		synced = append(synced, path)
		return nil
	}
	defer func() { auditDirSync = original }()

	// A previous attempt may have created a/b and failed before syncing root or
	// a; a retry must persist those entries instead of trusting their presence.
	if err := mkdirAuditDirDurable(dir, false); err != nil {
		t.Fatalf("mkdirAuditDirDurable() error = %v", err)
	}
	for _, want := range []string{root, filepath.Join(root, "a"), dir} {
		if !slices.Contains(synced, want) {
			t.Fatalf("synced directories = %v, want %s synced", synced, want)
		}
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
