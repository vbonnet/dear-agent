package mergeloop

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

type jobLister []PR

func (l jobLister) ListOpen(context.Context, string, int) ([]PR, error) { return l, nil }

type jobRebaser struct {
	calls map[int]int
	err   error
}

func (r *jobRebaser) Rebase(_ context.Context, _ string, pr int) error {
	r.calls[pr]++
	return r.err
}

type jobLoop struct {
	t       *testing.T
	state   string
	now     time.Time
	rebaser *jobRebaser
	driver  *Driver
}

func newJobLoop(t *testing.T, cooldown time.Duration, prs ...PR) *jobLoop {
	t.Helper()
	l := &jobLoop{
		t: t, state: filepath.Join(t.TempDir(), "state.json"),
		now: time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC), rebaser: &jobRebaser{calls: map[int]int{}},
	}
	l.driver = &Driver{
		Repo: "owner/repo", Policy: NewPolicy(), Cap: 50, RebaseCooldown: cooldown,
		Deps: Deps{Lister: jobLister(prs), Rebaser: l.rebaser, Clock: func() time.Time { return l.now }, Audit: func(AuditEvent) {}},
	}
	l.restart()
	return l
}

func (l *jobLoop) restart() {
	l.t.Helper()
	tracker, err := LoadTracker("owner/repo", l.state)
	if err != nil {
		l.t.Fatal(err)
	}
	l.driver.Tracker = tracker
}

func (l *jobLoop) tickAfter(wait time.Duration) TickResult {
	l.t.Helper()
	l.now = l.now.Add(wait)
	result, err := l.driver.Tick(context.Background())
	if err != nil {
		l.t.Fatal(err)
	}
	return result
}

func behind(number int) PR {
	return PR{Number: number, MergeStateStatus: "BEHIND", Mergeable: "MERGEABLE"}
}

func (l *jobLoop) want(pr, rebases int, when string) {
	l.t.Helper()
	if got := l.rebaser.calls[pr]; got != rebases {
		l.t.Fatalf("%s: PR %d was rebased %d times, want %d", when, pr, got, rebases)
	}
}

func TestJobCooldownHoldsASecondRebase(t *testing.T) {
	l := newJobLoop(t, 30*time.Minute, behind(1))
	if result := l.tickAfter(0); result.Rebased != 1 {
		t.Fatalf("first tick: Rebased = %d, want 1", result.Rebased)
	}
	for range 2 {
		if result := l.tickAfter(10 * time.Minute); result.Rebased != 0 || result.Skipped != 1 {
			t.Fatalf("inside the cooldown: Rebased = %d, Skipped = %d, want 0 and 1", result.Rebased, result.Skipped)
		}
	}
	l.want(1, 1, "inside the cooldown")
	l.tickAfter(11 * time.Minute)
	l.want(1, 2, "after the cooldown")
}

func TestJobCooldownSurvivesARestart(t *testing.T) {
	l := newJobLoop(t, 30*time.Minute, behind(1))
	l.tickAfter(0)
	l.restart()
	l.tickAfter(10 * time.Minute)
	l.want(1, 1, "a new process inside the cooldown")
}

func TestJobCooldownIsPerPullRequest(t *testing.T) {
	l := newJobLoop(t, 30*time.Minute, behind(1))
	l.tickAfter(0)
	l.driver.Deps.Lister = jobLister{behind(1), behind(2)}
	l.tickAfter(10 * time.Minute)
	l.want(1, 1, "inside its cooldown")
	l.want(2, 1, "newly opened")
}

func TestJobCooldownOffRebasesEveryTick(t *testing.T) {
	l := newJobLoop(t, 0, behind(1))
	for range 3 {
		l.tickAfter(time.Minute)
	}
	l.want(1, 3, "with no cooldown")
}

func TestJobAgentSpawnLeavesCooldownAlone(t *testing.T) {
	l := newJobLoop(t, 30*time.Minute, behind(1))
	l.tickAfter(0)
	l.driver.Tracker.RecordAgentSpawn(1, "failure", "session", l.now.Add(10*time.Minute))
	l.tickAfter(31 * time.Minute)
	l.want(1, 2, "after the cooldown, with an agent started in between")
}

// A rebase that failed started no CI run, so there is nothing to wait for.
func TestJobFailedRebaseIsRetriedBeforeTheCooldownEnds(t *testing.T) {
	l := newJobLoop(t, 30*time.Minute, behind(1))
	l.rebaser.err = errors.New("the head moved")
	l.tickAfter(0)
	l.rebaser.err = nil
	l.tickAfter(20 * time.Minute)
	l.want(1, 2, "20 minutes after a failed rebase")
	l.tickAfter(20 * time.Minute)
	l.want(1, 2, "20 minutes after the rebase that worked")
}
