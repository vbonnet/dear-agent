package ops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/sandboxgc"
	"github.com/vbonnet/dear-agent/agm/internal/session"
)

func TestArchiveOperationContextPropagatesCancellation(t *testing.T) {
	requestCtx, cancel := context.WithCancel(context.Background())
	cancel()
	got := archiveOperationContext(&OpContext{Context: requestCtx})
	select {
	case <-got.Done():
	default:
		t.Fatal("archive operation context lost request cancellation")
	}
	if fallback := archiveOperationContext(&OpContext{}); fallback == nil {
		t.Fatal("archive operation context fallback is nil")
	}
}

func TestArchiveSessionSerializesWithAPIDeliveryMutationLock(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	storage := dolt.NewMockAdapter()
	m := &manifest.Manifest{
		SchemaVersion: manifest.SchemaVersion,
		SessionID:     "api-archive-lock-id",
		Name:          "api-archive-lock",
		Harness:       "openai",
		IsTest:        true,
		CreatedAt:     time.Now().Add(-time.Hour),
		UpdatedAt:     time.Now().Add(-time.Hour),
		Context:       manifest.Context{Project: t.TempDir()},
	}
	if err := storage.CreateSession(m); err != nil {
		t.Fatalf("CreateSession() error: %v", err)
	}

	type archiveOutcome struct {
		result *ArchiveSessionResult
		err    error
	}
	archiveStarted := make(chan struct{})
	archiveDone := make(chan archiveOutcome, 1)
	err := WithAPISessionLockContext(t.Context(), m.SessionID, func() error {
		go func() {
			close(archiveStarted)
			result, archiveErr := ArchiveSession(&OpContext{Context: t.Context(), Storage: storage}, &ArchiveSessionRequest{
				Identifier: m.SessionID,
				Force:      true,
			})
			archiveDone <- archiveOutcome{result: result, err: archiveErr}
		}()
		<-archiveStarted
		select {
		case outcome := <-archiveDone:
			return errors.Join(fmt.Errorf("archive crossed the API delivery mutation lock: result=%#v", outcome.result), outcome.err)
		case <-time.After(100 * time.Millisecond):
		}
		current, getErr := storage.GetSession(m.SessionID)
		if getErr != nil {
			return getErr
		}
		if current.Lifecycle == manifest.LifecycleArchived {
			return fmt.Errorf("archive mutated lifecycle before acquiring the shared lock")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("hold API delivery mutation lock: %v", err)
	}
	select {
	case outcome := <-archiveDone:
		if outcome.err != nil {
			t.Fatalf("ArchiveSession() error: %v", outcome.err)
		}
		if outcome.result == nil || outcome.result.SessionID != m.SessionID {
			t.Fatalf("ArchiveSession() result = %#v", outcome.result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("archive did not continue after API delivery mutation lock released")
	}
	current, err := storage.GetSession(m.SessionID)
	if err != nil {
		t.Fatalf("GetSession() error: %v", err)
	}
	if current.Lifecycle != manifest.LifecycleArchived {
		t.Fatalf("archive lifecycle = %q, want archived", current.Lifecycle)
	}
}

type testExternalArchiver func(context.Context, *manifest.Manifest) []ExternalArchiveOutcome

func (f testExternalArchiver) ArchiveExternalSession(ctx context.Context, m *manifest.Manifest) []ExternalArchiveOutcome {
	return f(ctx, m)
}

func TestArchiveSession_IsolatedStoreSkipsHostCleanup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	adapter, err := dolt.NewSQLiteAdapter(filepath.Join(t.TempDir(), "agm.db"))
	if err != nil {
		t.Fatalf("NewSQLiteAdapter() error: %v", err)
	}
	t.Cleanup(func() { _ = adapter.Close() })

	m := &manifest.Manifest{
		SchemaVersion: manifest.SchemaVersion,
		SessionID:     "isolated-cleanup-id",
		Name:          "isolated-cleanup-session",
		Harness:       "agy",
		CreatedAt:     time.Now().Add(-time.Hour),
		UpdatedAt:     time.Now().Add(-time.Hour),
		Context:       manifest.Context{Project: t.TempDir()},
		Tmux:          manifest.Tmux{SessionName: "isolated-cleanup-session"},
	}
	if err := adapter.CreateSession(m); err != nil {
		t.Fatalf("CreateSession() error: %v", err)
	}
	pendingDir := filepath.Join(home, ".agm", "pending", m.Name)
	if err := os.MkdirAll(pendingDir, 0o700); err != nil {
		t.Fatalf("MkdirAll(pending) error: %v", err)
	}
	marker := filepath.Join(pendingDir, "message.json")
	if err := os.WriteFile(marker, []byte("pending"), 0o600); err != nil {
		t.Fatalf("WriteFile(marker) error: %v", err)
	}

	ctx := &OpContext{
		Storage: adapter,
		ExternalSessionArchiver: testExternalArchiver(func(context.Context, *manifest.Manifest) []ExternalArchiveOutcome {
			return []ExternalArchiveOutcome{{Provider: "test", Status: ExternalArchiveSkipped}}
		}),
	}
	if _, err := ArchiveSession(ctx, &ArchiveSessionRequest{Identifier: m.SessionID, Force: true}); err != nil {
		t.Fatalf("ArchiveSession() error: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("isolated archive removed host pending marker: %v", err)
	}
}

func TestArchiveSession_TestManifestSkipsHostCleanup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	storage := dolt.NewMockAdapter()
	m := &manifest.Manifest{
		SchemaVersion: manifest.SchemaVersion,
		SessionID:     "test-manifest-cleanup-id",
		Name:          "test-manifest-cleanup-session",
		Harness:       "agy",
		IsTest:        true,
		CreatedAt:     time.Now().Add(-time.Hour),
		UpdatedAt:     time.Now().Add(-time.Hour),
		Context:       manifest.Context{Project: t.TempDir()},
		Tmux:          manifest.Tmux{SessionName: "test-manifest-cleanup-session"},
	}
	if err := storage.CreateSession(m); err != nil {
		t.Fatalf("CreateSession() error: %v", err)
	}
	pendingDir := filepath.Join(home, ".agm", "pending", m.Name)
	if err := os.MkdirAll(pendingDir, 0o700); err != nil {
		t.Fatalf("MkdirAll(pending) error: %v", err)
	}
	marker := filepath.Join(pendingDir, "message.json")
	if err := os.WriteFile(marker, []byte("pending"), 0o600); err != nil {
		t.Fatalf("WriteFile(marker) error: %v", err)
	}

	ctx := &OpContext{
		Storage: storage,
		ExternalSessionArchiver: testExternalArchiver(func(context.Context, *manifest.Manifest) []ExternalArchiveOutcome {
			return []ExternalArchiveOutcome{{Provider: "test", Status: ExternalArchiveSkipped}}
		}),
	}
	if _, err := ArchiveSession(ctx, &ArchiveSessionRequest{Identifier: m.SessionID, Force: true}); err != nil {
		t.Fatalf("ArchiveSession() error: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("test manifest archive removed host pending marker: %v", err)
	}
}

func TestCleanupSandboxDirWithChecker_RemovesOwnedSandbox(t *testing.T) {
	home := t.TempDir()
	base := filepath.Join(home, ".agm", "sandboxes")
	sessionID := "sandbox-cleanup-owned-session"
	sandboxDir := filepath.Join(base, sessionID)
	mergedPath := filepath.Join(sandboxDir, "merged")
	if err := os.MkdirAll(filepath.Join(mergedPath, "repo0"), 0o700); err != nil {
		t.Fatalf("MkdirAll(sandbox) error: %v", err)
	}
	if err := os.WriteFile(filepath.Join(mergedPath, "repo0", "marker"), []byte("owned"), 0o600); err != nil {
		t.Fatalf("WriteFile(marker) error: %v", err)
	}

	var unmounted []string
	checker := &sandboxgc.Checker{
		Base: base,
		ListMounts: func(context.Context) ([]string, error) {
			return nil, nil
		},
		ListProcPaths: func(context.Context) ([]sandboxgc.ProcPath, error) {
			return nil, nil
		},
		Unmount: func(path string) error {
			unmounted = append(unmounted, path)
			return nil
		},
		Remove: os.RemoveAll,
	}
	removed, existed, _ := cleanupSandboxDirWithChecker(sessionID, mergedPath, base, checker)
	if !removed {
		t.Fatal("cleanupSandboxDirWithChecker() removed=false, want owned sandbox removed")
	}
	if !existed {
		t.Fatal("cleanupSandboxDirWithChecker() existed=false, want true for an owned sandbox that was present")
	}
	if _, err := os.Stat(sandboxDir); !os.IsNotExist(err) {
		t.Fatalf("sandbox still exists after cleanup: %v", err)
	}
	if len(unmounted) == 0 || unmounted[0] != mergedPath {
		t.Fatalf("unmount calls = %v, want explicit merged path first", unmounted)
	}
}

func TestCleanupSandboxDirWithChecker_RejectsUnownedMergedPath(t *testing.T) {
	home := t.TempDir()
	base := filepath.Join(home, ".agm", "sandboxes")
	sessionID := "sandbox-cleanup-boundary-session"
	sandboxDir := filepath.Join(base, sessionID)
	if err := os.MkdirAll(filepath.Join(sandboxDir, "merged"), 0o700); err != nil {
		t.Fatalf("MkdirAll(sandbox) error: %v", err)
	}
	unownedPath := filepath.Join(home, "unowned", "merged")
	if err := os.MkdirAll(unownedPath, 0o700); err != nil {
		t.Fatalf("MkdirAll(unowned) error: %v", err)
	}

	var unmounted, removed []string
	checker := &sandboxgc.Checker{
		Base:          base,
		ListMounts:    func(context.Context) ([]string, error) { return nil, nil },
		ListProcPaths: func(context.Context) ([]sandboxgc.ProcPath, error) { return nil, nil },
		Unmount: func(path string) error {
			unmounted = append(unmounted, path)
			return nil
		},
		Remove: func(path string) error {
			removed = append(removed, path)
			return os.RemoveAll(path)
		},
	}
	gotRemoved, gotExisted, _ := cleanupSandboxDirWithChecker(sessionID, unownedPath, base, checker)
	if gotRemoved {
		t.Fatal("cleanupSandboxDirWithChecker() removed=true for unattributed merged path")
	}
	// The refusal is a real problem (mismatched attribution), not "nothing to
	// remove" — it must surface as a failure, not be conflated with the
	// benign "no sandbox directory" case.
	if !gotExisted {
		t.Fatal("cleanupSandboxDirWithChecker() existed=false, want true — refusing an unattributed path is a failure worth surfacing, not a no-op")
	}
	if len(unmounted) != 0 || len(removed) != 0 {
		t.Fatalf("destructive calls for unattributed path: unmounted=%v removed=%v", unmounted, removed)
	}
	if _, err := os.Stat(sandboxDir); err != nil {
		t.Fatalf("owned sandbox was not preserved: %v", err)
	}
	if _, err := os.Stat(unownedPath); err != nil {
		t.Fatalf("unowned path was not preserved: %v", err)
	}
}

// TestCleanupSandboxDirWithChecker_AbsentSandboxIsNotAFailure proves the one
// legitimate reason cleanupSandboxDirWithChecker reports existed=false: there
// was never a sandbox directory to remove. This must stay distinct from a
// removal failure (fix for ce-93lw.27 gap #3) so callers don't surface a
// "sandbox cleanup failed" warning when there was simply nothing to clean up.
func TestCleanupSandboxDirWithChecker_AbsentSandboxIsNotAFailure(t *testing.T) {
	home := t.TempDir()
	base := filepath.Join(home, ".agm", "sandboxes")
	sessionID := "sandbox-cleanup-absent-session"
	mergedPath := filepath.Join(base, sessionID, "merged")

	checker := &sandboxgc.Checker{
		Base:          base,
		ListMounts:    func(context.Context) ([]string, error) { return nil, nil },
		ListProcPaths: func(context.Context) ([]sandboxgc.ProcPath, error) { return nil, nil },
		Unmount:       func(string) error { return nil },
		Remove:        os.RemoveAll,
	}
	removed, existed, _ := cleanupSandboxDirWithChecker(sessionID, mergedPath, base, checker)
	if removed {
		t.Fatal("cleanupSandboxDirWithChecker() removed=true for a sandbox that was never created")
	}
	if existed {
		t.Fatal("cleanupSandboxDirWithChecker() existed=true for a sandbox that was never created — want false (not a failure)")
	}
}

func TestCleanupSandboxDirWithChecker_RetriesOnlyTransientLiveProcess(t *testing.T) {
	type testCase struct {
		name           string
		attempts       int
		retryDelay     time.Duration
		listProcPaths  func(context.Context, string, int) ([]sandboxgc.ProcPath, error)
		listMounts     func(sandboxDir string) ([]string, error)
		wantRemoved    bool
		wantProcScans  int
		wantMountScans int
		wantElapsed    time.Duration
		wantUnmounts   int
	}
	tests := []testCase{
		{
			name:     "transient holder exits within grace",
			attempts: 5,
			listProcPaths: func(_ context.Context, sandboxDir string, call int) ([]sandboxgc.ProcPath, error) {
				if call < 3 {
					return []sandboxgc.ProcPath{{PID: 25153, Path: filepath.Join(sandboxDir, "upper", "repo0")}}, nil
				}
				return nil, nil
			},
			wantRemoved:    true,
			wantProcScans:  3,
			wantMountScans: 1,
			wantElapsed:    20 * time.Millisecond,
			wantUnmounts:   2,
		},
		{
			name:     "persistent holder exhausts grace",
			attempts: 3,
			listProcPaths: func(_ context.Context, sandboxDir string, _ int) ([]sandboxgc.ProcPath, error) {
				return []sandboxgc.ProcPath{{PID: 30001, Path: filepath.Join(sandboxDir, "merged", "repo0")}}, nil
			},
			wantProcScans: 3,
			wantElapsed:   20 * time.Millisecond,
		},
		{
			name:     "unreadable process state fails closed without retry",
			attempts: 5,
			listProcPaths: func(context.Context, string, int) ([]sandboxgc.ProcPath, error) {
				return nil, errors.New("lsof unavailable")
			},
			wantProcScans: 1,
		},
		{
			name:     "surviving mount fails closed without retry",
			attempts: 5,
			listProcPaths: func(context.Context, string, int) ([]sandboxgc.ProcPath, error) {
				return nil, nil
			},
			listMounts: func(sandboxDir string) ([]string, error) {
				return []string{filepath.Join(sandboxDir, "merged")}, nil
			},
			wantProcScans:  1,
			wantMountScans: 1,
			wantUnmounts:   2,
		},
		{
			name:       "retry shares the original cancellation deadline",
			attempts:   5,
			retryDelay: 2 * time.Millisecond,
			listProcPaths: func(ctx context.Context, sandboxDir string, call int) ([]sandboxgc.ProcPath, error) {
				if call == 1 {
					return []sandboxgc.ProcPath{{PID: 25153, Path: filepath.Join(sandboxDir, "upper")}}, nil
				}
				<-ctx.Done()
				return nil, ctx.Err()
			},
			wantProcScans: 2,
			wantElapsed:   10 * time.Millisecond,
		},
		{
			name:       "in-flight process scan is canceled at shared deadline",
			attempts:   5,
			retryDelay: 2 * time.Millisecond,
			listProcPaths: func(ctx context.Context, _ string, _ int) ([]sandboxgc.ProcPath, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
			wantProcScans: 1,
			wantElapsed:   10 * time.Millisecond,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			base := filepath.Join(home, ".agm", "sandboxes")
			sessionID := "sandbox-cleanup-retry"
			sandboxDir := filepath.Join(base, sessionID)
			mergedPath := filepath.Join(sandboxDir, "merged")
			if err := os.MkdirAll(filepath.Join(mergedPath, "repo0"), 0o700); err != nil {
				t.Fatalf("MkdirAll(sandbox) error: %v", err)
			}

			retryDelay := tt.retryDelay
			if retryDelay == 0 {
				retryDelay = 10 * time.Millisecond
			}
			var procScans, mountScans, unmounts, removes int
			firstUnmountProcScans := -1

			checker := &sandboxgc.Checker{
				Base: base,
				ListProcPaths: func(ctx context.Context) ([]sandboxgc.ProcPath, error) {
					procScans++
					return tt.listProcPaths(ctx, sandboxDir, procScans)
				},
				ListMounts: func(context.Context) ([]string, error) {
					mountScans++
					if tt.listMounts != nil {
						return tt.listMounts(sandboxDir)
					}
					return nil, nil
				},
				Unmount: func(string) error {
					if firstUnmountProcScans < 0 {
						firstUnmountProcScans = procScans
					}
					unmounts++
					return nil
				},
				Remove: func(path string) error {
					removes++
					return os.RemoveAll(path)
				},
			}
			// Timeouts and retry sleeps must advance on the same clock.
			var got bool
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				got, _, _ = cleanupSandboxDirWithCheckerAndRetry(
					sessionID,
					mergedPath,
					base,
					checker,
					tt.attempts,
					retryDelay,
					time.Sleep, time.Now,
				)
				if elapsed := time.Since(start); elapsed != tt.wantElapsed {
					t.Fatalf("cleanup took %v of its grace period, want %v", elapsed, tt.wantElapsed)
				}
			})
			if got != tt.wantRemoved {
				t.Fatalf("cleanup result = %v, want %v", got, tt.wantRemoved)
			}
			if procScans != tt.wantProcScans {
				t.Fatalf("process scans = %d, want %d", procScans, tt.wantProcScans)
			}
			if mountScans != tt.wantMountScans {
				t.Fatalf("mount scans = %d, want %d", mountScans, tt.wantMountScans)
			}
			if unmounts != tt.wantUnmounts {
				t.Fatalf("unmount calls = %d, want %d", unmounts, tt.wantUnmounts)
			}
			if unmounts > 0 && firstUnmountProcScans != tt.wantProcScans {
				t.Fatalf("first unmount followed %d process scan(s), want %d complete process gate(s)",
					firstUnmountProcScans, tt.wantProcScans)
			}
			wantRemoves := 0
			if tt.wantRemoved {
				wantRemoves = 1
			}
			if removes != wantRemoves {
				t.Fatalf("remove calls = %d, want %d", removes, wantRemoves)
			}
			_, statErr := os.Stat(sandboxDir)
			if tt.wantRemoved && !os.IsNotExist(statErr) {
				t.Fatalf("sandbox still exists after cleanup: %v", statErr)
			}
			if !tt.wantRemoved && statErr != nil {
				t.Fatalf("sandbox was not preserved: %v", statErr)
			}
		})
	}
}

func TestCleanupSandboxDirWithChecker_RefreshesSettingsDuringRetryGrace(t *testing.T) {
	home := t.TempDir()
	base := filepath.Join(home, ".agm", "sandboxes")
	sessionID := "sandbox-settings-retry"
	sandboxDir := filepath.Join(base, sessionID)
	mergedPath := filepath.Join(sandboxDir, "merged")
	upperClaude := filepath.Join(sandboxDir, "upper", ".claude")
	targetClaude := filepath.Join(home, "repo", ".claude")
	for _, dir := range []string{mergedPath, upperClaude, targetClaude} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("MkdirAll(%s) error: %v", dir, err)
		}
	}
	if err := os.Symlink(targetClaude, filepath.Join(mergedPath, ".claude")); err != nil {
		t.Fatalf("Symlink(merged .claude) error: %v", err)
	}
	upperSettings := filepath.Join(upperClaude, "settings.local.json")
	if err := os.WriteFile(upperSettings, []byte("initial"), 0o600); err != nil {
		t.Fatalf("WriteFile(initial settings) error: %v", err)
	}

	var procScans int
	checker := &sandboxgc.Checker{
		Base: base,
		ListProcPaths: func(context.Context) ([]sandboxgc.ProcPath, error) {
			procScans++
			if procScans == 1 {
				return []sandboxgc.ProcPath{{PID: 25153, Path: filepath.Join(sandboxDir, "upper")}}, nil
			}
			return nil, nil
		},
		ListMounts: func(context.Context) ([]string, error) { return nil, nil },
		Unmount:    func(string) error { return nil },
		Remove:     os.RemoveAll,
	}

	var shutdownWriteErr error
	var removed bool
	synctest.Test(t, func(t *testing.T) {
		removed, _, _ = cleanupSandboxDirWithCheckerAndRetry(
			sessionID,
			mergedPath,
			base,
			checker,
			3,
			10*time.Millisecond,
			func(delay time.Duration) {
				shutdownWriteErr = os.WriteFile(upperSettings, []byte("final shutdown rules"), 0o600)
				time.Sleep(delay)
			},
			time.Now,
		)
	})
	if shutdownWriteErr != nil {
		t.Fatalf("WriteFile(shutdown settings) error: %v", shutdownWriteErr)
	}
	if !removed {
		t.Fatal("cleanup did not remove sandbox after transient holder exited")
	}
	preserved, err := os.ReadFile(filepath.Join(targetClaude, "settings.local.json"))
	if err != nil {
		t.Fatalf("ReadFile(preserved settings) error: %v", err)
	}
	if string(preserved) != "final shutdown rules" {
		t.Fatalf("preserved settings = %q, want final shutdown rules", preserved)
	}
}

type archiveReloadStorage struct {
	dolt.Storage
}

func TestArchiveSession_ReloadedSandboxOwnershipControlsCleanup(t *testing.T) {
	tests := []struct {
		name        string
		gc          bool
		keepSandbox bool
		invalid     bool
		outOfBase   bool
		wantRemoved bool
	}{
		{name: "complete ownership removes exact sandbox", wantRemoved: true},
		{name: "session GC preserves complete ownership", gc: true},
		{name: "keep sandbox preserves complete ownership", keepSandbox: true},
		{name: "incomplete ownership preserves sandbox", invalid: true},
		{name: "out of host base ownership preserves sandbox", outOfBase: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			base := filepath.Join(home, ".agm", "sandboxes")
			sessionID := "archive-reload-" + strings.ReplaceAll(tt.name, " ", "-")
			ownershipBase := base
			if tt.outOfBase {
				ownershipBase = filepath.Join(t.TempDir(), ".agm", "sandboxes")
			}
			sandboxDir := filepath.Join(ownershipBase, sessionID)
			mergedPath := filepath.Join(sandboxDir, "merged")
			workingDir := filepath.Join(mergedPath, "repo0")
			if err := os.MkdirAll(workingDir, 0o700); err != nil {
				t.Fatalf("MkdirAll(sandbox) error: %v", err)
			}
			marker := filepath.Join(workingDir, "marker")
			if err := os.WriteFile(marker, []byte("owned"), 0o600); err != nil {
				t.Fatalf("WriteFile(marker) error: %v", err)
			}

			adapter, err := dolt.NewSQLiteAdapter(filepath.Join(t.TempDir(), "agm.db"))
			if err != nil {
				t.Fatalf("NewSQLiteAdapter() error: %v", err)
			}
			t.Cleanup(func() { _ = adapter.Close() })

			now := time.Now().UTC().Truncate(time.Microsecond)
			sandbox := &manifest.SandboxConfig{
				Enabled:    true,
				ID:         sessionID,
				Provider:   "mock",
				MergedPath: mergedPath,
				WorkingDir: workingDir,
				CreatedAt:  now,
			}
			if tt.invalid {
				sandbox.Provider = ""
			}
			m := &manifest.Manifest{
				SchemaVersion: manifest.SchemaVersion,
				SessionID:     sessionID,
				Name:          sessionID,
				Harness:       "codex-cli",
				CreatedAt:     now,
				UpdatedAt:     now,
				Sandbox:       sandbox,
			}
			if err := adapter.CreateSession(m); err != nil {
				t.Fatalf("CreateSession() error: %v", err)
			}

			reloaded, err := adapter.GetSession(sessionID)
			if err != nil {
				t.Fatalf("GetSession() before archive error: %v", err)
			}
			if tt.invalid && reloaded.Sandbox != nil {
				t.Fatalf("invalid Sandbox = %#v, want nil after reload", reloaded.Sandbox)
			}
			if !tt.invalid && reloaded.Sandbox == nil {
				t.Fatal("valid Sandbox = nil after reload")
			}

			var cleanupCalls int
			checker := &sandboxgc.Checker{
				Base:          base,
				ListMounts:    func(context.Context) ([]string, error) { return nil, nil },
				ListProcPaths: func(context.Context) ([]sandboxgc.ProcPath, error) { return nil, nil },
				Unmount:       func(string) error { return nil },
				Remove:        os.RemoveAll,
			}
			ctx := &OpContext{
				Storage: archiveReloadStorage{Storage: adapter},
				ExternalSessionArchiver: testExternalArchiver(func(context.Context, *manifest.Manifest) []ExternalArchiveOutcome {
					return []ExternalArchiveOutcome{{Provider: "test", Status: ExternalArchiveSkipped}}
				}),
				archiveSandboxCleaner: func(id, merged string) (bool, bool, string) {
					cleanupCalls++
					return cleanupSandboxDirWithChecker(id, merged, base, checker)
				},
			}
			if tt.gc {
				if result, err := GC(ctx, &GCRequest{Force: true}); err != nil || result.Archived != 1 {
					t.Fatalf("GC = %+v, %v, want one archive", result, err)
				}
			} else if result, err := ArchiveSession(ctx, &ArchiveSessionRequest{
				Identifier: sessionID, Force: true, KeepSandbox: tt.keepSandbox,
			}); err != nil {
				t.Fatalf("ArchiveSession() error: %v", err)
			} else if result.SandboxCleaned != tt.wantRemoved {
				t.Fatalf("SandboxCleaned = %v, want %v", result.SandboxCleaned, tt.wantRemoved)
			}
			wantCleanupCalls := 0
			if tt.wantRemoved {
				wantCleanupCalls = 1
			}
			if cleanupCalls != wantCleanupCalls {
				t.Fatalf("cleanup calls = %d, want %d", cleanupCalls, wantCleanupCalls)
			}
			_, statErr := os.Stat(sandboxDir)
			if tt.wantRemoved && !os.IsNotExist(statErr) {
				t.Fatalf("sandbox still exists after owned cleanup: %v", statErr)
			}
			if !tt.wantRemoved && statErr != nil {
				t.Fatalf("sandbox was not preserved: %v", statErr)
			}
			archived, err := adapter.GetSession(sessionID)
			if err != nil {
				t.Fatalf("GetSession() after archive error: %v", err)
			}
			if archived.Lifecycle != manifest.LifecycleArchived {
				t.Fatalf("Lifecycle = %q, want archived", archived.Lifecycle)
			}
		})
	}
}

func TestArchiveSession_StoppedSession(t *testing.T) {
	storage := dolt.NewMockAdapter()
	tmux := session.NewMockTmux()

	now := time.Now()
	m := &manifest.Manifest{
		SchemaVersion: "2",
		SessionID:     "sid-stopped",
		Name:          "stopped-session",
		Harness:       "claude-code",
		CreatedAt:     now.Add(-24 * time.Hour),
		UpdatedAt:     now.Add(-1 * time.Hour),
		Lifecycle:     "",
		State:         "DONE",
		Tmux:          manifest.Tmux{SessionName: "stopped-session"},
		Context:       manifest.Context{Project: "/tmp/test"},
	}
	storage.CreateSession(m)
	// No tmux session — session is stopped

	ctx := &OpContext{Storage: storage, Tmux: tmux}
	result, err := ArchiveSession(ctx, &ArchiveSessionRequest{
		Identifier: "sid-stopped",
		Force:      true,
	})
	if err != nil {
		t.Fatalf("ArchiveSession failed: %v", err)
	}

	if result.PreviousStatus != "stopped" {
		t.Errorf("expected previous status 'stopped', got %q", result.PreviousStatus)
	}

	// Verify lifecycle is now archived
	updated, _ := storage.GetSession("sid-stopped")
	if updated.Lifecycle != manifest.LifecycleArchived {
		t.Errorf("expected lifecycle 'archived', got %q", updated.Lifecycle)
	}
}

func TestArchiveSession_AlreadyArchivedReturnsError(t *testing.T) {
	storage := dolt.NewMockAdapter()
	tmux := session.NewMockTmux()

	now := time.Now()
	m := &manifest.Manifest{
		SchemaVersion: "2",
		SessionID:     "sid-archived",
		Name:          "archived-session",
		Harness:       "claude-code",
		CreatedAt:     now,
		UpdatedAt:     now,
		Lifecycle:     manifest.LifecycleArchived,
		Tmux:          manifest.Tmux{SessionName: "archived-session"},
	}
	storage.CreateSession(m)

	ctx := &OpContext{Storage: storage, Tmux: tmux}
	_, err := ArchiveSession(ctx, &ArchiveSessionRequest{
		Identifier: "sid-archived",
	})
	if err == nil {
		t.Fatal("expected error for already-archived session")
	}
}

// TestArchiveSession_ReapingSessionCanBeArchived verifies that sessions stuck
// in "reaping" lifecycle (reaper crashed) can be manually archived.
// Regression: sessions stuck as stopped/OFFLINE after reaper failure.
func TestArchiveSession_ReapingSessionCanBeArchived(t *testing.T) {
	storage := dolt.NewMockAdapter()
	tmux := session.NewMockTmux()

	now := time.Now()
	m := &manifest.Manifest{
		SchemaVersion: "2",
		SessionID:     "sid-reaping",
		Name:          "reaping-session",
		Harness:       "claude-code",
		CreatedAt:     now.Add(-24 * time.Hour),
		UpdatedAt:     now.Add(-1 * time.Hour),
		Lifecycle:     manifest.LifecycleReaping,
		State:         "DONE",
		Tmux:          manifest.Tmux{SessionName: "reaping-session"},
		Context:       manifest.Context{Project: "/tmp/test"},
	}
	storage.CreateSession(m)
	// No tmux session — reaper crashed, session stuck

	ctx := &OpContext{Storage: storage, Tmux: tmux}
	result, err := ArchiveSession(ctx, &ArchiveSessionRequest{
		Identifier: "sid-reaping",
		Force:      true,
	})
	if err != nil {
		t.Fatalf("ArchiveSession failed for reaping session: %v", err)
	}

	if result.PreviousStatus != "stopped" {
		t.Errorf("expected previous status 'stopped', got %q", result.PreviousStatus)
	}

	// Verify lifecycle transitioned to archived
	updated, _ := storage.GetSession("sid-reaping")
	if updated.Lifecycle != manifest.LifecycleArchived {
		t.Errorf("expected lifecycle 'archived', got %q", updated.Lifecycle)
	}
}

// TestListSessions_ArchivedSessionNotShownByDefault verifies that archived
// sessions are hidden from default list view.
// Regression: sessions stuck as stopped/OFFLINE appeared in default list.
func TestListSessions_ArchivedSessionNotShownByDefault(t *testing.T) {
	storage := dolt.NewMockAdapter()
	tmux := session.NewMockTmux()

	now := time.Now()
	// Active session
	active := &manifest.Manifest{
		SchemaVersion: "2",
		SessionID:     "sid-active",
		Name:          "active-session",
		Harness:       "claude-code",
		CreatedAt:     now,
		UpdatedAt:     now,
		Lifecycle:     "",
		Tmux:          manifest.Tmux{SessionName: "active-session"},
	}
	// Archived session
	archived := &manifest.Manifest{
		SchemaVersion: "2",
		SessionID:     "sid-archived",
		Name:          "archived-session",
		Harness:       "claude-code",
		CreatedAt:     now,
		UpdatedAt:     now,
		Lifecycle:     manifest.LifecycleArchived,
		Tmux:          manifest.Tmux{SessionName: "archived-session"},
	}
	storage.CreateSession(active)
	storage.CreateSession(archived)
	tmux.Sessions["active-session"] = true

	ctx := &OpContext{Storage: storage, Tmux: tmux}
	result, err := ListSessions(ctx, &ListSessionsRequest{})
	if err != nil {
		t.Fatalf("ListSessions failed: %v", err)
	}

	if len(result.Sessions) != 1 {
		t.Errorf("expected 1 session in default list, got %d", len(result.Sessions))
	}
	if len(result.Sessions) > 0 && result.Sessions[0].Name != "active-session" {
		t.Errorf("expected active-session, got %s", result.Sessions[0].Name)
	}
}

// TestListSessions_StoppedSessionShowsCorrectStatus verifies the display
// of sessions with dead tmux.
func TestListSessions_StoppedSessionShowsCorrectStatus(t *testing.T) {
	storage := dolt.NewMockAdapter()
	tmux := session.NewMockTmux()

	now := time.Now()
	m := &manifest.Manifest{
		SchemaVersion: "2",
		SessionID:     "sid-stopped",
		Name:          "stopped-session",
		Harness:       "claude-code",
		CreatedAt:     now,
		UpdatedAt:     now,
		Lifecycle:     "",
		Tmux:          manifest.Tmux{SessionName: "stopped-session"},
	}
	storage.CreateSession(m)
	// No tmux session

	ctx := &OpContext{Storage: storage, Tmux: tmux}
	result, err := ListSessions(ctx, &ListSessionsRequest{})
	if err != nil {
		t.Fatalf("ListSessions failed: %v", err)
	}

	if len(result.Sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(result.Sessions))
	}
	if result.Sessions[0].Status != "stopped" {
		t.Errorf("expected status 'stopped', got %q", result.Sessions[0].Status)
	}
}

// TestFullExitArchiveFlow_StoppedToArchived simulates the full flow:
// session stops → archive → verify no longer appears as stopped/OFFLINE.
// Regression test for: sessions stuck as stopped/OFFLINE after exit.
func TestFullExitArchiveFlow_StoppedToArchived(t *testing.T) {
	storage := dolt.NewMockAdapter()
	tmux := session.NewMockTmux()

	now := time.Now()
	m := &manifest.Manifest{
		SchemaVersion: "2",
		SessionID:     "sid-test",
		Name:          "test-session",
		Harness:       "claude-code",
		CreatedAt:     now.Add(-24 * time.Hour),
		UpdatedAt:     now.Add(-1 * time.Hour),
		Lifecycle:     "",
		State:         "DONE",
		Tmux:          manifest.Tmux{SessionName: "test-session"},
		Context:       manifest.Context{Project: "/tmp/test"},
	}
	storage.CreateSession(m)

	ctx := &OpContext{Storage: storage, Tmux: tmux}

	// Step 1: Session is active
	tmux.Sessions["test-session"] = true
	list1, _ := ListSessions(ctx, &ListSessionsRequest{})
	if len(list1.Sessions) != 1 || list1.Sessions[0].Status != "active" {
		t.Fatalf("expected active session, got %v", list1.Sessions)
	}

	// Step 2: Tmux dies (simulates Claude exit)
	delete(tmux.Sessions, "test-session")
	list2, _ := ListSessions(ctx, &ListSessionsRequest{})
	if len(list2.Sessions) != 1 || list2.Sessions[0].Status != "stopped" {
		t.Fatalf("expected stopped session, got %v", list2.Sessions)
	}

	// Step 3: Archive the stopped session
	_, err := ArchiveSession(ctx, &ArchiveSessionRequest{
		Identifier: "sid-test",
		Force:      true,
	})
	if err != nil {
		t.Fatalf("ArchiveSession failed: %v", err)
	}

	// Step 4: Session should NOT appear in default list
	list3, _ := ListSessions(ctx, &ListSessionsRequest{})
	if len(list3.Sessions) != 0 {
		t.Errorf("expected 0 sessions after archive, got %d (status: %s)",
			len(list3.Sessions), list3.Sessions[0].Status)
	}

	// Step 5: Session should appear in "all" list as archived
	list4, _ := ListSessions(ctx, &ListSessionsRequest{Status: "all"})
	if len(list4.Sessions) != 1 {
		t.Fatalf("expected 1 session in 'all' list, got %d", len(list4.Sessions))
	}
	if list4.Sessions[0].Status != "archived" {
		t.Errorf("expected status 'archived' in 'all' list, got %q", list4.Sessions[0].Status)
	}
}

// TestArchiveSession_RecordsTrustEvent verifies that a trust event is
// written to the trust JSONL file after a successful archive. When git is
// not available (as in tests), zero commits are found so false_completion
// is expected.
func TestArchiveSession_RecordsTrustEvent(t *testing.T) {
	cleanup := setupTrustDir(t)
	defer cleanup()

	storage := dolt.NewMockAdapter()
	tmux := session.NewMockTmux()

	now := time.Now()
	m := &manifest.Manifest{
		SchemaVersion: "2",
		SessionID:     "sid-trust",
		Name:          "trust-test-session",
		Harness:       "claude-code",
		CreatedAt:     now.Add(-2 * time.Hour),
		UpdatedAt:     now.Add(-10 * time.Minute),
		Lifecycle:     "",
		State:         "DONE",
		Tmux:          manifest.Tmux{SessionName: "trust-test-session"},
		Context:       manifest.Context{Project: "/tmp/nonexistent"},
	}
	storage.CreateSession(m)

	ctx := &OpContext{Storage: storage, Tmux: tmux}
	_, err := ArchiveSession(ctx, &ArchiveSessionRequest{
		Identifier: "sid-trust",
		Force:      true,
	})
	if err != nil {
		t.Fatalf("ArchiveSession failed: %v", err)
	}

	// Trust event must have been recorded (success or false_completion).
	events, readErr := readTrustEvents("trust-test-session")
	if readErr != nil {
		t.Fatalf("readTrustEvents: %v", readErr)
	}
	if len(events) == 0 {
		t.Fatal("expected at least one trust event after archive, got none")
	}
	et := events[0].EventType
	if et != TrustEventSuccess && et != TrustEventFalseCompletion {
		t.Errorf("unexpected trust event type %q; want success or false_completion", et)
	}
}
