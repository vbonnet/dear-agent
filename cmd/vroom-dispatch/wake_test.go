package main

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

var wakeEpoch = time.Date(2026, time.December, 24, 9, 0, 0, 0, time.UTC)

func snap(backlog int, facts map[string]string, workers ...string) *wakeSnapshot {
	s := &wakeSnapshot{facts: facts, workers: map[string]bool{}, backlog: backlog}
	if s.facts == nil {
		s.facts = map[string]string{}
	}
	for _, w := range workers {
		s.workers[w] = true
	}
	return s
}

// wakeRig plays one supervisor against its decision core. Every wake is
// answered with a heartbeat ackDelay later unless mute is set.
type wakeRig struct {
	t      *testing.T
	role   *roleWake
	now    time.Time
	beat   time.Time
	mute   bool
	idle   bool
	queued bool // agm still holds the last wake
	wakes  []wakeReason
}

const ackDelay = 10 * time.Second

func newWakeRig(t *testing.T, interval, fallback time.Duration) *wakeRig {
	return &wakeRig{t: t, role: newRoleWake(interval, fallback), now: wakeEpoch, idle: true}
}

func (r *wakeRig) step(s *wakeSnapshot) wakeDecision {
	r.now = r.now.Add(healthCheckInterval)
	o := wakeObservation{now: r.now, beat: r.beat, idle: r.idle, queued: r.queued, snapshot: s}
	d := r.role.decide(o)
	if d.reason != wakeNone {
		r.wakes = append(r.wakes, d.reason)
		r.role.handedOver(o, d.reason, !r.queued)
		if !r.mute {
			r.beat = r.now.Add(ackDelay)
		}
	} else if d.refreshBeat {
		r.beat = r.now
	}
	return d
}

func (r *wakeRig) run(d time.Duration, s *wakeSnapshot) {
	for end := r.now.Add(d); r.now.Before(end); {
		r.step(s)
	}
}

func (r *wakeRig) expect(want ...wakeReason) {
	r.t.Helper()
	if !slices.Equal(r.wakes, want) {
		r.t.Fatalf("wakes = %v, want %v", r.wakes, want)
	}
}

func TestWakeQuietMeshTicksOnlyOnFallback(t *testing.T) {
	r := newWakeRig(t, time.Minute, 30*time.Minute)
	r.run(65*time.Minute, snap(0, map[string]string{"ce-1": "is ready at P3"}))
	r.expect(wakeStart, wakeFallback, wakeFallback)
}

func TestWakeOnChangeNamesItAndKeepsTheMinimumGap(t *testing.T) {
	r := newWakeRig(t, 90*time.Second, 30*time.Minute)
	r.step(snap(0, nil))
	// 30s and 60s after the start wake the change is known but held back.
	changed := snap(0, map[string]string{"ce-1": "is ready at P1"})
	for range 2 {
		if d := r.step(changed); d.reason != wakeNone {
			t.Fatalf("woke %s inside the role's interval", d.reason)
		}
	}
	d := r.step(changed)
	if d.reason != wakeChanged || !slices.Equal(d.changes, []string{"ce-1 is ready at P1"}) {
		t.Fatalf("decision = %+v", d)
	}
	r.run(10*time.Minute, changed)
	r.expect(wakeStart, wakeChanged)
}

func TestWakeIgnoresConditionsThatClearFirst(t *testing.T) {
	r := newWakeRig(t, 3*time.Minute, 30*time.Minute)
	r.step(snap(0, nil))
	r.step(snap(0, map[string]string{"worker-1": "is waiting on a prompt"}, "worker-1"))
	r.run(10*time.Minute, snap(0, nil, "worker-1"))
	r.expect(wakeStart)
}

func TestWakeWhenWorkerEndsEvenIfItWasNeverReported(t *testing.T) {
	r := newWakeRig(t, 3*time.Minute, 30*time.Minute)
	r.step(snap(0, nil))
	r.step(snap(0, nil, "worker-1")) // appears and ends between two wakes
	var last wakeDecision
	for len(r.wakes) < 2 {
		last = r.step(snap(0, nil))
	}
	if last.reason != wakeChanged || !slices.Equal(last.changes, []string{"worker-1 ended"}) {
		t.Fatalf("decision = %+v", last)
	}
}

func TestWakeBacklogRetriesBackOffAndResetOnChange(t *testing.T) {
	r := newWakeRig(t, 90*time.Second, 30*time.Minute)
	stuck := snap(1, map[string]string{"ce-1": "is ready at P1"})
	var gaps []time.Duration
	last := time.Time{}
	for len(r.wakes) < 7 {
		if r.step(stuck).reason != wakeNone {
			if !last.IsZero() {
				gaps = append(gaps, r.now.Sub(last))
			}
			last = r.now
		}
	}
	want := []time.Duration{90 * time.Second, 3 * time.Minute, 6 * time.Minute, 12 * time.Minute, 24 * time.Minute, 30 * time.Minute}
	if !slices.Equal(gaps, want) {
		t.Fatalf("backlog gaps = %v, want %v", gaps, want)
	}
	r.run(2*time.Minute, snap(2, map[string]string{"ce-1": "is ready at P1", "ce-2": "is ready at P1"}))
	r.run(2*time.Minute, snap(2, map[string]string{"ce-1": "is ready at P1", "ce-2": "is ready at P1"}))
	if got := r.wakes[7:]; !slices.Equal(got, []wakeReason{wakeChanged, wakeBacklog}) {
		t.Fatalf("wakes after new work = %v", got)
	}
}

func TestWakeIdleHeartbeatStaysFreshOnlyWhileVouchedFor(t *testing.T) {
	r := newWakeRig(t, time.Minute, 30*time.Minute)
	quiet := snap(0, nil)
	r.run(20*time.Minute, quiet)
	if age := r.now.Sub(r.beat); age > time.Minute {
		t.Fatalf("idle heartbeat is %s old", age)
	}
	// A running turn, a dead process or an unreadable pane is not idle.
	r.idle = false
	held := r.beat
	r.run(5*time.Minute, quiet)
	if !r.beat.Equal(held) {
		t.Fatal("heartbeat was refreshed for a supervisor nobody vouched for")
	}
	r.expect(wakeStart)
}

func TestUnacknowledgedWakeGoesStaleAndIsRepeated(t *testing.T) {
	r := newWakeRig(t, time.Minute, 30*time.Minute)
	quiet := snap(0, nil)
	r.run(5*time.Minute, quiet)
	r.mute = true
	changed := snap(0, map[string]string{"disk pressure": "is critical"})
	r.step(changed)
	r.expect(wakeStart, wakeChanged)
	sent := r.now
	before := r.beat
	for r.now.Sub(sent) < wakeAckTimeout-healthCheckInterval {
		if d := r.step(changed); d.refreshBeat || d.reason != wakeNone {
			t.Fatalf("%s after an unanswered wake: %+v", r.now.Sub(sent), d)
		}
	}
	if !r.beat.Equal(before) {
		t.Fatal("heartbeat moved while a wake was outstanding")
	}
	r.mute = false
	r.step(changed)
	r.expect(wakeStart, wakeChanged, wakeUnacknowledged)
	r.run(5*time.Minute, changed)
	r.expect(wakeStart, wakeChanged, wakeUnacknowledged)
}

func TestUnansweredWakesBackOffToTheFallback(t *testing.T) {
	r := newWakeRig(t, time.Minute, 30*time.Minute)
	r.mute = true
	var gaps []time.Duration
	last := time.Time{}
	for len(r.wakes) < 6 {
		if d := r.step(snap(0, nil)); d.refreshBeat {
			t.Fatal("heartbeat refreshed while a wake was unanswered")
		} else if d.reason != wakeNone {
			if !last.IsZero() {
				gaps = append(gaps, r.now.Sub(last))
			}
			last = r.now
		}
	}
	want := []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute, 30 * time.Minute}
	if !slices.Equal(gaps, want) {
		t.Fatalf("re-send gaps = %v, want %v", gaps, want)
	}
	// One answer ends it, and the next unanswered wake starts over.
	r.beat = r.now.Add(time.Second)
	r.wakes = nil
	r.run(37*time.Minute, snap(0, nil))
	r.expect(wakeFallback, wakeUnacknowledged)
}

func TestQueuedWakeIsNotRepeatedAndGoesStale(t *testing.T) {
	r := newWakeRig(t, time.Minute, 30*time.Minute)
	r.run(5*time.Minute, snap(0, nil))
	r.mute = true
	changed := snap(0, map[string]string{"disk pressure": "is critical"})
	r.step(changed)
	r.queued = true
	held := r.beat
	// The turn that keeps the session busy may beat, which answers nothing.
	r.beat = r.now.Add(time.Second)
	r.run(10*time.Hour, changed)
	r.expect(wakeStart, wakeChanged)
	if r.now.Sub(r.beat) < 9*time.Hour || r.beat.Before(held) {
		t.Fatalf("heartbeat of a stuck supervisor is %s old", r.now.Sub(r.beat))
	}
	// Once agm lets go of it, the supervisor gets the usual time to answer.
	r.queued = false
	r.run(wakeAckTimeout-healthCheckInterval, changed)
	r.expect(wakeStart, wakeChanged)
	r.beat = r.now.Add(time.Second)
	r.run(10*time.Minute, changed)
	r.expect(wakeStart, wakeChanged)
}

func TestClockSetBackDoesNotSilenceWakes(t *testing.T) {
	const back = 6 * time.Hour
	quiet, critical := snap(0, nil), snap(0, map[string]string{"disk pressure": "is critical"})

	r := newWakeRig(t, time.Minute, 30*time.Minute)
	r.run(10*time.Minute, quiet)
	r.now = r.now.Add(-back)
	r.step(quiet)
	if r.beat.After(r.now) {
		t.Errorf("idle heartbeat was left %s in the future", r.beat.Sub(r.now))
	}
	r.run(time.Minute, critical)
	r.expect(wakeStart, wakeChanged)
	r.run(31*time.Minute, critical)
	r.expect(wakeStart, wakeChanged, wakeFallback)

	// An old heartbeat that now lies in the future answers nothing.
	r = newWakeRig(t, time.Minute, 30*time.Minute)
	r.run(10*time.Minute, quiet)
	r.mute = true
	r.step(critical)
	r.now = r.now.Add(-back)
	r.run(6*time.Minute, critical)
	r.expect(wakeStart, wakeChanged, wakeUnacknowledged)
}

func TestBlindRoleGoesBackToItsClockUntilProbesRecover(t *testing.T) {
	r := newWakeRig(t, 90*time.Second, 30*time.Minute)
	quiet := snap(0, nil)
	r.run(10*time.Minute, quiet)
	r.run(2*healthCheckInterval, nil)
	r.expect(wakeStart) // two blind looks are tolerated
	r.wakes = nil
	r.run(9*time.Minute, nil)
	if len(r.wakes) != 6 {
		t.Fatalf("%d wakes in 9 blind minutes, want one per 90s: %v", len(r.wakes), r.wakes)
	}
	r.wakes = nil
	r.run(10*time.Minute, quiet)
	r.expect()
}

func TestFailedSendStaysDueAndIsNotVouchedFor(t *testing.T) {
	role := newRoleWake(time.Minute, 30*time.Minute)
	o := wakeObservation{now: wakeEpoch, beat: wakeEpoch.Add(-time.Hour), idle: true, snapshot: snap(0, nil)}
	for range 3 { // never delivered
		o.now = o.now.Add(healthCheckInterval)
		if d := role.decide(o); d.reason != wakeStart || d.refreshBeat {
			t.Fatalf("decision after a failed send = %+v", d)
		}
	}
}

func TestDescribeChangesIsBounded(t *testing.T) {
	pending := map[string]string{}
	for i := range maxWakeChanges + 3 {
		pending[fmt.Sprintf("ce-%02d", i)] = "is ready at P1"
	}
	got := describeChanges(pending)
	if len(got) != maxWakeChanges+1 || got[maxWakeChanges] != "and 3 more" {
		t.Fatalf("describeChanges = %v", got)
	}
}

// TestSimulatedDay replays a scripted day through the real supervisors' decision
// cores and counts wakes. It is a simulation of the policy, not a measurement
// of a mesh: the clock figure is 86400s divided by each role's interval.
func TestSimulatedDay(t *testing.T) {
	const day = 24 * time.Hour
	clock := 0
	for _, sup := range supervisors {
		clock += int(day / sup.TickInterval)
	}

	// busy scripts a working day: a bead becomes ready every 20 minutes, gets a
	// worker 5 minutes later that runs 45 minutes, every sixth worker blocks on
	// a prompt for 10 minutes, and disk pressure spikes twice.
	busy := func(at time.Duration, sup supervisor) *wakeSnapshot {
		s := snap(0, map[string]string{})
		for i := range int(day / (20 * time.Minute)) {
			ready := time.Duration(i) * 20 * time.Minute
			bead, worker := fmt.Sprintf("ce-%d", i), fmt.Sprintf("worker-ce-%d", i)
			switch age := at - ready; {
			case age < 0 || age >= 50*time.Minute:
			case age < 5*time.Minute:
				if sup.Role != "overseer" {
					s.facts[bead] = "is ready at P1"
				}
				if sup.Role == "orchestrator" {
					s.backlog++
				}
			default:
				if sup.Role == "orchestrator" {
					s.workers[worker] = true
				}
				if i%6 == 0 && age >= 20*time.Minute && age < 30*time.Minute && sup.Role != "meta-orchestrator" {
					s.facts[worker] = "is waiting on a prompt"
				}
			}
		}
		if sup.Role == "overseer" {
			s.facts["disk pressure"] = "is below critical"
			if h := at.Hours(); (h >= 6 && h < 7) || (h >= 18 && h < 19) {
				s.facts["disk pressure"] = "is critical"
			}
		}
		return s
	}
	quiet := func(time.Duration, supervisor) *wakeSnapshot { return snap(0, nil) }

	for _, tc := range []struct {
		name   string
		script func(time.Duration, supervisor) *wakeSnapshot
		most   int
	}{{"quiet", quiet, 3 * 49}, {"busy", busy, 600}} {
		total := 0
		for _, sup := range supervisors {
			r := newWakeRig(t, sup.TickInterval, defaultWakeFallback)
			for r.now.Sub(wakeEpoch) < day {
				r.step(tc.script(r.now.Sub(wakeEpoch), sup))
			}
			counts := map[wakeReason]int{}
			for _, w := range r.wakes {
				counts[w]++
			}
			t.Logf("simulated %s day, %s: %d wakes %v (clock %d)", tc.name, sup.Name, len(r.wakes), counts, int(day/sup.TickInterval))
			total += len(r.wakes)
		}
		t.Logf("simulated %s day, mesh: %d wakes, clock %d", tc.name, total, clock)
		if total > tc.most {
			t.Errorf("%s day took %d wakes, want at most %d", tc.name, total, tc.most)
		}
	}
}
