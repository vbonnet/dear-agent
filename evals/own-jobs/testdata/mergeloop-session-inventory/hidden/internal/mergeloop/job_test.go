package mergeloop

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

type jobWorld struct {
	prs                      []PR
	inventory                error
	rebased, merged, spawned []int
}

func (w *jobWorld) ListOpen(context.Context, string, int) ([]PR, error) { return w.prs, nil }

func (w *jobWorld) Rebase(_ context.Context, _ string, pr int) error {
	w.rebased = append(w.rebased, pr)
	return nil
}

func (w *jobWorld) Merge(_ context.Context, _ string, pr int) error {
	w.merged = append(w.merged, pr)
	return nil
}

func (w *jobWorld) ActiveSession(context.Context, string, int) (bool, error) {
	return false, w.inventory
}

func (w *jobWorld) Spawn(_ context.Context, request AgentRequest) (string, error) {
	w.spawned = append(w.spawned, request.PRNumber)
	return request.SessionName, nil
}

func (w *jobWorld) tick(t *testing.T) {
	t.Helper()
	tracker, err := LoadTracker("owner/repo", filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	driver := &Driver{
		Repo: "owner/repo", Policy: NewPolicy(), Tracker: tracker, Cap: 50,
		Deps: Deps{Lister: w, Rebaser: w, Merger: w, Spawner: w, Clock: func() time.Time { return now }, Audit: func(AuditEvent) {}},
	}
	if _, err := driver.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func jobPRs() []PR {
	check := func(verdict CheckVerdict) []Check {
		return []Check{{Name: "ci", Required: true, Verdict: verdict}}
	}
	return []PR{
		{Number: 1, MergeStateStatus: "BEHIND", Mergeable: "MERGEABLE"},
		{Number: 2, Mergeable: "CONFLICTING"},
		{Number: 3, MergeStateStatus: "CLEAN", Mergeable: "MERGEABLE", Checks: check(CheckFail)},
		{Number: 4, MergeStateStatus: "CLEAN", Mergeable: "MERGEABLE", Checks: check(CheckPass)},
	}
}

func TestJobUnknownInventoryStartsNoAgent(t *testing.T) {
	w := &jobWorld{prs: jobPRs(), inventory: errors.New("agm did not answer")}
	w.tick(t)
	if len(w.spawned) != 0 {
		t.Errorf("agents were started for %v while the session list was unknown", w.spawned)
	}
}

func TestJobUnknownInventoryStillRebasesAndMerges(t *testing.T) {
	w := &jobWorld{prs: jobPRs(), inventory: errors.New("agm did not answer")}
	w.tick(t)
	if len(w.rebased) != 1 || len(w.merged) != 1 {
		t.Errorf("rebased %v and merged %v, want one of each", w.rebased, w.merged)
	}
}

func TestJobKnownInventoryStillStartsAnAgent(t *testing.T) {
	w := &jobWorld{prs: jobPRs()}
	w.tick(t)
	if len(w.spawned) != 2 {
		t.Errorf("agents were started for %v, want PRs 2 and 3", w.spawned)
	}
}
