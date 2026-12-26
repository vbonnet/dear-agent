package dolt_test

import (
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

func workerResultFixture(at time.Time) *manifest.WorkerResult {
	return &manifest.WorkerResult{
		SchemaVersion: manifest.WorkerResultSchemaVersion,
		Status:        manifest.WorkerResultDoneWithConcerns,
		Summary:       "Fixed the \"retry\" loop.\nIt's bounded now.",
		PullRequests:  []string{"https://github.com/owner/repo/pull/12"},
		Evidence:      []manifest.WorkerEvidence{{Check: "unit tests", Command: `go test -run 'A|B' ./...`, Outcome: manifest.EvidencePassed}},
		Concerns:      "The limit is a guess.",
		SubmittedAt:   at,
	}
}

func seedWorkerSession(t *testing.T, adapter dolt.Storage, id string) {
	t.Helper()
	now := time.Now().UTC()
	if err := adapter.CreateSession(&manifest.Manifest{
		SchemaVersion: manifest.SchemaVersion, SessionID: id, Name: id, Harness: "claude-code",
		CreatedAt: now, UpdatedAt: now,
		Context: manifest.Context{Project: t.TempDir()},
		Tmux:    manifest.Tmux{SessionName: id},
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
}

func loadWorkerSession(t *testing.T, adapter dolt.Storage, id string) *manifest.Manifest {
	t.Helper()
	m, err := adapter.GetSession(id)
	if err != nil {
		t.Fatalf("get session: %v", err)
	}
	return m
}

// retryConflicts writes again when Dolt refuses a write because it overlapped
// another one. SQLite takes turns instead.
func retryConflicts(write func() error) error {
	err := write()
	for range 20 {
		if err == nil || !strings.Contains(err.Error(), "Error 1213") {
			break
		}
		err = write()
	}
	return err
}

// checkWorkerResultStore is the storage contract behind a submission, run
// against every store that offers it.
func checkWorkerResultStore(t *testing.T, adapter interface {
	dolt.Storage
	dolt.WorkerResultStore
}) {
	t.Helper()
	const id = "worker-result-session"
	seedWorkerSession(t, adapter, id)
	stale := loadWorkerSession(t, adapter, id)

	watcher := loadWorkerSession(t, adapter, id)
	watcher.State = manifest.StateWorking
	watcher.FinalOutput = "earlier tail"
	if err := adapter.UpdateSession(watcher); err != nil {
		t.Fatalf("update session: %v", err)
	}

	first := workerResultFixture(time.Now().UTC())
	if err := adapter.RecordWorkerResult(t.Context(), id, first); err != nil {
		t.Fatalf("RecordWorkerResult: %v", err)
	}
	got := loadWorkerSession(t, adapter, id)
	if !reflect.DeepEqual(got.WorkerResult, first) {
		t.Fatalf("stored result = %+v, want %+v", got.WorkerResult, first)
	}
	if got.State != manifest.StateWorking || got.FinalOutput != "earlier tail" {
		t.Fatalf("submission changed other metadata: state=%q output=%q", got.State, got.FinalOutput)
	}

	// A writer that loaded the record before the submission saves it now.
	if err := adapter.UpdateSession(stale); err != nil {
		t.Fatalf("stale update: %v", err)
	}
	if got := loadWorkerSession(t, adapter, id).WorkerResult; !reflect.DeepEqual(got, first) {
		t.Fatalf("a stale writer erased the submission: %+v", got)
	}

	second := workerResultFixture(first.SubmittedAt.Add(time.Second))
	second.Summary = "second answer"
	if err := adapter.RecordWorkerResult(t.Context(), id, second); err != nil {
		t.Fatalf("resubmit: %v", err)
	}
	if got := loadWorkerSession(t, adapter, id).WorkerResult; got.Summary != "second answer" {
		t.Fatalf("resubmission not stored: %+v", got)
	}
	// Whole-record writers save older copies while the worker submits.
	for i := range 40 {
		copies := []*manifest.Manifest{loadWorkerSession(t, adapter, id), loadWorkerSession(t, adapter, id)}
		latest := workerResultFixture(second.SubmittedAt.Add(time.Duration(i+1) * time.Second))
		var wg sync.WaitGroup
		for _, old := range copies {
			wg.Go(func() {
				if err := retryConflicts(func() error { return adapter.UpdateSession(old) }); err != nil {
					t.Errorf("overlapping update: %v", err)
				}
			})
		}
		wg.Go(func() {
			if err := retryConflicts(func() error { return adapter.RecordWorkerResult(t.Context(), id, latest) }); err != nil {
				t.Errorf("overlapping submission: %v", err)
			}
		})
		wg.Wait()
		if got := loadWorkerSession(t, adapter, id).WorkerResult; got == nil || !got.SubmittedAt.Equal(latest.SubmittedAt) {
			t.Fatalf("round %d: an overlapping update erased the submission: %+v", i, got)
		}

		// Another one overlaps the watcher, which stamps the same result.
		old, stamped := loadWorkerSession(t, adapter, id), loadWorkerSession(t, adapter, id)
		stamped.ClaimWorkerResult(latest.SubmittedAt.Add(time.Millisecond), true)
		for _, m := range []*manifest.Manifest{old, stamped} {
			wg.Go(func() {
				if err := retryConflicts(func() error { return adapter.UpdateSession(m) }); err != nil {
					t.Errorf("overlapping update: %v", err)
				}
			})
		}
		wg.Wait()
		if got := loadWorkerSession(t, adapter, id).WorkerResult; got.CompletionAt.IsZero() {
			t.Fatalf("round %d: an overlapping update erased the completion's stamp: %+v", i, got)
		}
	}
	if err := adapter.RecordWorkerResult(t.Context(), "no-such-session", first); err == nil {
		t.Fatal("recorded a result on a session that does not exist")
	}
}

func TestWorkerResultStoreSQLite(t *testing.T) {
	adapter, err := dolt.NewSQLiteAdapter(filepath.Join(t.TempDir(), "agm.db"))
	if err != nil {
		t.Fatalf("NewSQLiteAdapter: %v", err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
	checkWorkerResultStore(t, adapter)
}

func TestWorkerResultStoreMock(t *testing.T) {
	checkWorkerResultStore(t, dolt.NewMockAdapter())
}
