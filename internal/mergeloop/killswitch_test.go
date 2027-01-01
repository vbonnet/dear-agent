package mergeloop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakePause struct {
	paused bool
	reason string
	err    error
}

func (f fakePause) Paused(context.Context) (bool, string, error) { return f.paused, f.reason, f.err }

func greenPR(n int) PR {
	return PR{Number: n, MergeStateStatus: "CLEAN", Mergeable: "MERGEABLE",
		Checks: []Check{reqCheck("ci", CheckPass)}}
}

// An engaged kill switch stops the tick before any action, including listing.
func TestTick_PausedPerformsNoAction(t *testing.T) {
	prs := []PR{greenPR(1), {Number: 2, MergeStateStatus: "BEHIND", Mergeable: "MERGEABLE"}}
	reb, mer := &fakeRebaser{}, &fakeMerger{}
	var audits []AuditEvent
	d, _ := newTestDriver(t, prs, &Deps{Rebaser: reb, Merger: mer,
		Audit: func(e AuditEvent) { audits = append(audits, e) }})
	d.Pause = fakePause{paused: true, reason: "pause file present"}

	res, err := d.Tick(context.Background())
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if !res.Paused || res.PauseReason != "pause file present" {
		t.Errorf("res.Paused=%v reason=%q, want paused with the switch's reason", res.Paused, res.PauseReason)
	}
	if len(reb.calls)+len(mer.calls) != 0 || res.OpenPRs != 0 {
		t.Errorf("paused tick acted: rebases=%v merges=%v open=%d", reb.calls, mer.calls, res.OpenPRs)
	}
	if !hasAction(audits, "paused") {
		t.Errorf("audit actions = %v, want a paused event", auditActions(audits))
	}
}

// A switch that cannot be read must stop the tick, never be read as "off".
func TestTick_UnreadableKillSwitchFailsClosed(t *testing.T) {
	mer := &fakeMerger{}
	d, _ := newTestDriver(t, []PR{greenPR(1)}, &Deps{Merger: mer})
	d.Pause = fakePause{err: errors.New("HTTP 502")}

	res, err := d.Tick(context.Background())
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if !res.Paused || !strings.Contains(res.PauseReason, "failing closed") {
		t.Errorf("res = %+v, want a fail-closed pause", res)
	}
	if len(mer.calls) != 0 {
		t.Errorf("merged %v despite an unreadable kill switch", mer.calls)
	}
}

// duringPass is a lister and merger that runs a hook in the middle of a pass,
// after the driver's first look at the kill switch.
type duringPass struct {
	fakeLister
	fakeMerger
	onList, onMerge func()
}

func (p *duringPass) ListOpen(ctx context.Context, repo string, limit int) ([]PR, error) {
	p.onList()
	return p.fakeLister.ListOpen(ctx, repo, limit)
}

func (p *duringPass) Merge(ctx context.Context, repo string, pr PR) error {
	p.onMerge()
	return p.fakeMerger.Merge(ctx, repo, pr)
}

// A switch that engages after a pass has started must stop the next merge and
// end the pass, without paging anyone about the pull request it held.
func TestTick_KillSwitchEngagedDuringAPassStopsTheNextMerge(t *testing.T) {
	on := fakePause{paused: true, reason: "stop now"}
	for name, tc := range map[string]struct {
		to          fakePause
		afterMerge  bool
		wantMerges  int
		wantInCause string
	}{
		"turned on before the first merge":  {on, false, 0, "stop now"},
		"unreadable before the first merge": {fakePause{err: errors.New("HTTP 502")}, false, 0, "failing closed"},
		"turned on during the first merge":  {on, true, 1, "stop now"},
	} {
		t.Run(name, func(t *testing.T) {
			sw := &fakePause{}
			flip, nothing := func() { *sw = tc.to }, func() {}
			pass := &duringPass{onList: flip, onMerge: nothing}
			if tc.afterMerge {
				pass.onList, pass.onMerge = nothing, flip
			}
			pass.prs = []PR{greenPR(1), greenPR(2), {Number: 3, MergeStateStatus: "BEHIND", Mergeable: "MERGEABLE"}}
			reb := &fakeRebaser{}
			var audits []AuditEvent
			d, tr := newTestDriver(t, nil, &Deps{Merger: pass, Rebaser: reb,
				Audit: func(e AuditEvent) { audits = append(audits, e) }})
			d.Deps.Lister, d.Pause, d.StallThreshold = pass, sw, time.Minute
			for n := 1; n <= 2; n++ { // Both have been ready for longer than that.
				tr.Get(n, d.now())
				tr.NoteActionable(n, true, d.now().Add(-time.Hour))
			}

			res, err := d.Tick(context.Background())
			if err != nil {
				t.Fatalf("Tick: %v", err)
			}
			if len(pass.calls) != tc.wantMerges || res.MergeAttempts != tc.wantMerges {
				t.Errorf("merged %v (attempts=%d), want %d", pass.calls, res.MergeAttempts, tc.wantMerges)
			}
			if len(reb.calls) != 0 {
				t.Errorf("rebased %v after the kill switch engaged", reb.calls)
			}
			if !res.Paused || !strings.Contains(res.PauseReason, tc.wantInCause) {
				t.Errorf("paused=%v reason=%q, want a pause for %q", res.Paused, res.PauseReason, tc.wantInCause)
			}
			// The audit names the pull request the switch held: the next one in line.
			held := tc.wantMerges + 1
			var pauses []AuditEvent
			for _, ev := range audits {
				if ev.Action == "paused" {
					pauses = append(pauses, ev)
				}
			}
			if len(pauses) != 1 || pauses[0].PR != held || !strings.Contains(pauses[0].Detail, tc.wantInCause) {
				t.Errorf("paused events = %+v, want one that holds #%d for %q", pauses, held, tc.wantInCause)
			}
			if res.Escalated != 0 || res.Stalled != 0 {
				t.Errorf("escalated=%d stalled=%d, want neither for a paused PR", res.Escalated, res.Stalled)
			}
			if _, err := os.Stat(tr.path); err != nil {
				t.Errorf("what the pass did before the pause was not saved: %v", err)
			}
		})
	}
}

func TestFilePause(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mergeloop.paused")
	fp := FilePause{Path: path}
	if paused, _, err := fp.Paused(context.Background()); paused || err != nil {
		t.Fatalf("absent file: paused=%v err=%v, want not paused", paused, err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	paused, reason, err := fp.Paused(context.Background())
	if !paused || err != nil || !strings.Contains(reason, path) {
		t.Errorf("present file: paused=%v reason=%q err=%v", paused, reason, err)
	}
	if paused, _, _ := (FilePause{}).Paused(context.Background()); paused {
		t.Error("empty path must never pause")
	}
}

func TestAnyPause_FirstEngagedOrUnreadableWins(t *testing.T) {
	ctx := context.Background()
	if p, _, _ := (AnyPause{fakePause{}, nil, fakePause{}}).Paused(ctx); p {
		t.Error("no engaged source must not pause")
	}
	if p, r, _ := (AnyPause{fakePause{}, fakePause{paused: true, reason: "var"}}).Paused(ctx); !p || r != "var" {
		t.Errorf("engaged source: paused=%v reason=%q", p, r)
	}
	if _, _, err := (AnyPause{fakePause{err: errors.New("x")}, fakePause{}}).Paused(ctx); err == nil {
		t.Error("unreadable source must surface its error")
	}
}

// Only one merge starts per tick; the other green PRs are held, not escalated.
func TestTick_PerTickMergeCap(t *testing.T) {
	mer := &fakeMerger{}
	var audits []AuditEvent
	d, _ := newTestDriver(t, []PR{greenPR(1), greenPR(2), greenPR(3)}, &Deps{Merger: mer,
		Audit: func(e AuditEvent) { audits = append(audits, e) }})
	d.MaxMergesPerTick = 1
	d.StallThreshold = time.Nanosecond

	res, err := d.Tick(context.Background())
	if err != nil {
		t.Fatalf("Tick: %v", err)
	}
	if len(mer.calls) != 1 || mer.calls[0] != 1 {
		t.Errorf("merger calls = %v, want [1]", mer.calls)
	}
	if res.Escalated != 0 || res.Stalled != 0 {
		t.Errorf("escalated=%d stalled=%d, want a held PR to be neither", res.Escalated, res.Stalled)
	}
	if !hasAction(audits, "merge_cap_held") {
		t.Errorf("audit actions = %v, want merge_cap_held", auditActions(audits))
	}
}

// A merge that may have been accepted uses up the tick; one that never started
// leaves it to the next PR.
func TestTick_OnlyAStartedMergeUsesUpTheTick(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"it may have merged":      {errors.New("merge confirmation timed out"), 1},
		"a gate refused":          {fmt.Errorf("%w: soak window", ErrNotReady), 2},
		"branch update requested": {fmt.Errorf("%w: branch update requested", ErrMergeNotStarted), 2},
	} {
		t.Run(name, func(t *testing.T) {
			mer := &fakeMerger{err: tc.err}
			d, _ := newTestDriver(t, []PR{greenPR(1), greenPR(2)}, &Deps{Merger: mer})
			d.MaxMergesPerTick = 1
			if _, err := d.Tick(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(mer.calls) != tc.want {
				t.Errorf("tried %v, want %d pull requests", mer.calls, tc.want)
			}
		})
	}
}
