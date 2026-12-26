package main

import (
	"fmt"
	"maps"
	"slices"
	"time"
)

// Event-driven supervisor wakes (-wake=events).
//
// On the clock (-wake=clock, the default) every supervisor session runs its own
// /loop, so each interval costs a model turn whether or not there is anything
// to decide. In events mode no /loop is sent. The Dispatch Advisor, which
// already polls workers and beads every healthCheckInterval without a model,
// diffs what it sees and prompts a supervisor for one tick when something that
// role acts on has changed.
//
// This file is the decision core: one roleWake per supervisor, no I/O and no
// clock of its own. wake_probe.go gathers the observations and carries the
// decisions out.

const (
	wakeClock  = "clock"
	wakeEvents = "events"

	defaultWakeFallback = 30 * time.Minute

	// wakeAckTimeout is how long a delivered wake may go without the heartbeat
	// every tick starts with. It equals the mesh-wide staleness threshold
	// (`agm supervisor status --stale-after`), so a second wake is sent when the
	// supervisor has become stale to its peers, not before. Each further one
	// waits twice as long, up to the fallback interval.
	wakeAckTimeout = 5 * time.Minute

	// wakeProbeFailureLimit is how many consecutive blind cycles are tolerated
	// before a role goes back to its clock interval, or gets a due wake although
	// agm's queue cannot be read. "Could not look" must never be read as "nothing
	// changed" for long.
	wakeProbeFailureLimit = 3

	// maxWakeChanges bounds the list of changes quoted in one wake prompt.
	maxWakeChanges = 8
)

type wakeReason string

const (
	wakeNone           wakeReason = ""
	wakeStart          wakeReason = "start"          // first wake since the dispatcher or the session started
	wakeChanged        wakeReason = "changed"        // something the role acts on changed
	wakeBacklog        wakeReason = "backlog"        // ready work has no worker; retried with a doubling wait
	wakeFallback       wakeReason = "fallback"       // nothing seen for the whole fallback interval
	wakeProbeFailed    wakeReason = "probe_failed"   // cannot see changes, so tick on the clock
	wakeUnacknowledged wakeReason = "unacknowledged" // the previous wake was never answered with a heartbeat
)

// workerEnded marks a live worker that is gone. Unlike every other fact it is
// news because something disappeared.
const workerEnded = "ended"

// wakeSnapshot is what one role could act on at one moment.
type wakeSnapshot struct {
	facts   map[string]string // subject -> condition; a subject with nothing to act on is absent
	workers map[string]bool   // live workers, so that one ending is noticed
	backlog int               // ready beads that no worker session is on
}

// wakeObservation is everything a decision depends on.
type wakeObservation struct {
	now      time.Time
	beat     time.Time     // authoritative heartbeat; zero when missing or unreadable
	idle     bool          // harness process verified alive and no turn running
	queued   bool          // agm is known to still hold a prompt of ours for this supervisor
	noQueue  bool          // agm may hold one, and its queue could not be read
	snapshot *wakeSnapshot // nil when a probe this role depends on failed
}

// wakeDecision asks for one wake, or for one heartbeat refresh, or for nothing.
type wakeDecision struct {
	reason      wakeReason
	changes     []string
	refreshBeat bool
}

// roleWake is the wake state of one supervisor.
type roleWake struct {
	interval time.Duration // the role's clock interval; also the shortest gap between wakes
	fallback time.Duration
	session  string // creation time of the session this state belongs to

	lastLook    time.Time
	lastWake    time.Time // when the last wake was sent, or last seen in agm's queue; zero before the first
	beatThen    time.Time // the heartbeat on record at lastWake
	awaitingAck bool
	ackWait     time.Duration
	mayBeQueued bool // a prompt of ours may sit in agm's queue, so look before deciding

	seen          *wakeSnapshot
	pending       map[string]string // changes no delivered wake has mentioned yet
	backlogWait   time.Duration
	probeFailures int
	queueFailures int // consecutive failed looks into agm's queue
}

func newRoleWake(interval, fallback time.Duration) *roleWake {
	return &roleWake{
		interval:    interval,
		fallback:    fallback,
		ackWait:     wakeAckTimeout,
		mayBeQueued: true, // a boot prompt, or a wake from before a restart
		pending:     map[string]string{},
		backlogWait: interval,
	}
}

// decide folds one observation into the state and returns what to do about it.
//
// A heartbeat newer than the last wake can only have come from the supervisor,
// because the dispatcher refreshes heartbeats only while no wake is owed or
// outstanding. That is what makes the heartbeat usable as the acknowledgement,
// and what lets an unanswered wake go stale for every reader.
func (r *roleWake) decide(o wakeObservation) wakeDecision {
	r.followClock(o.now)
	r.fold(o.snapshot)
	if o.noQueue {
		r.queueFailures++
	} else {
		r.queueFailures = 0
	}
	if o.queued {
		// The supervisor cannot have read it yet, and agm never expires it, so a
		// second one would only pile up behind it.
		if r.awaitingAck {
			r.lastWake, r.beatThen = o.now, o.beat
		}
		return wakeDecision{}
	}
	if r.awaitingAck && o.beat.After(r.lastWake) && !o.beat.Equal(r.beatThen) {
		r.awaitingAck, r.ackWait = false, wakeAckTimeout
	}
	if reason := r.due(o.now); reason != wakeNone {
		if o.noQueue && r.queueFailures < wakeProbeFailureLimit {
			// Look again before adding to a queue that may hold the last one. Not
			// for long: with no wake at all the supervisor would never tick again.
			return wakeDecision{}
		}
		return wakeDecision{reason: reason, changes: describeChanges(r.pending)}
	}
	age := o.now.Sub(o.beat) // negative after the clock was set back
	return wakeDecision{
		refreshBeat: !r.awaitingAck && o.idle && !o.beat.IsZero() && (age >= r.interval/2 || age < 0),
	}
}

// followClock moves lastWake along when the wall clock is set back. Left in the
// future, it would hold every wake until the clock caught up.
func (r *roleWake) followClock(now time.Time) {
	if back := r.lastLook.Sub(now); back > 0 && !r.lastWake.IsZero() {
		r.lastWake = r.lastWake.Add(-back)
	}
	r.lastLook = now
}

func (r *roleWake) due(now time.Time) wakeReason {
	since := now.Sub(r.lastWake)
	switch {
	case r.lastWake.IsZero():
		return wakeStart
	case r.awaitingAck && since >= r.ackWait:
		return wakeUnacknowledged
	case r.awaitingAck || since < r.interval:
		return wakeNone
	case len(r.pending) > 0:
		return wakeChanged
	case r.probeFailures >= wakeProbeFailureLimit:
		return wakeProbeFailed
	case r.seen != nil && r.seen.backlog > 0 && since >= r.backlogWait:
		return wakeBacklog
	case since >= r.fallback:
		return wakeFallback
	}
	return wakeNone
}

// fold records what changed since the previous snapshot. The first snapshot
// only sets the baseline: the start wake has the supervisor look at everything.
func (r *roleWake) fold(s *wakeSnapshot) {
	if s == nil {
		r.probeFailures++
		return
	}
	r.probeFailures = 0
	if r.seen != nil {
		for subject, condition := range s.facts {
			if r.seen.facts[subject] != condition {
				r.pending[subject] = condition
			}
		}
		for worker := range r.seen.workers {
			if !s.workers[worker] {
				r.pending[worker] = workerEnded
			}
		}
		// A condition that cleared before anyone was told is no longer news.
		maps.DeleteFunc(r.pending, func(subject, condition string) bool {
			return condition != workerEnded && s.facts[subject] == ""
		})
	}
	r.seen = s
}

// handedOver records a wake that agm delivered, queued, or may have delivered.
// o must be from before the send, or a fast supervisor's heartbeat could predate
// the wake it answers.
func (r *roleWake) handedOver(o wakeObservation, reason wakeReason, confirmed bool) {
	r.lastWake, r.beatThen, r.awaitingAck = o.now, o.beat, true
	r.mayBeQueued = !confirmed
	r.pending = map[string]string{}
	switch reason {
	case wakeBacklog:
		r.backlogWait = min(2*r.backlogWait, r.fallback)
	case wakeStart, wakeChanged:
		r.backlogWait = r.interval
	case wakeUnacknowledged:
		r.ackWait = min(2*r.ackWait, max(r.fallback, wakeAckTimeout))
	case wakeNone, wakeFallback, wakeProbeFailed:
	}
}

func describeChanges(pending map[string]string) []string {
	changes := make([]string, 0, len(pending))
	for _, subject := range slices.Sorted(maps.Keys(pending)) {
		changes = append(changes, subject+" "+pending[subject])
	}
	if extra := len(changes) - maxWakeChanges; extra > 0 {
		changes = append(changes[:maxWakeChanges], fmt.Sprintf("and %d more", extra))
	}
	return changes
}
