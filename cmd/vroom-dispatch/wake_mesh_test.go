package main

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/supervisorheartbeat"
)

// fakeMesh is an events-mode dispatcher whose agm, bd and tmux are scripts that
// answer from files, so that a test can break one of them the way the real one
// breaks. AGM_TMUX_SOCKET is unset, as on an ordinary host.
type fakeMesh struct {
	t     *testing.T
	home  string
	state *sessionState
	w     *waker
}

const (
	idleClaude = "❯\n  ? for shortcuts"
	noQueue    = "=== Message Queue Summary ===\n\n  Pending:   0\n\nNo queued messages found."
	sendOK     = `echo "✓ Sent to '$3' from 'vroom-dispatch' [ID: 1-vroom-dispatch-001]"`
	sendQueued = `echo "⏳ Queued to '$3' (session PERMISSION) [ID: 1-vroom-dispatch-001]"`
)

func newFakeMesh(t *testing.T) *fakeMesh {
	origPressure := hostPressure
	t.Cleanup(func() { hostPressure = origPressure })
	hostPressure = func(context.Context) (map[string]string, error) { return map[string]string{}, nil }

	m := &fakeMesh{t: t, home: t.TempDir()}
	bin := t.TempDir()
	writeFakeAGM(t, bin, `cd "$MESH" || exit 9
case "$1 $2" in
"session list") [ ! -e list-fails ] && printf '%s\n' vroom-meta-orchestrator vroom-orchestrator vroom-overseer ;;
"session new") cat new-error >&2; exit 1 ;;
"session queue") cat queue ;;
"supervisor status") cat status ;;
"send msg") echo "$3" >> sent; . ./on-send ;;
esac`)
	for name, body := range map[string]string{
		"bd":   `echo '[]'`,
		"tmux": `[ "$1 $2" = "-S $MESH/.agm/agm.sock" ] || { echo "no server running" >&2; exit 1; }; cat "$MESH/pane"`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(m.home, ".agm", "vroom"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("MESH", m.home)
	t.Setenv("HOME", m.home)
	t.Setenv("AGM_TMUX_SOCKET", "")
	m.write("queue", noQueue)
	m.write("pane", idleClaude)
	m.write("on-send", sendOK)
	m.write("sent", "")
	m.write("status", `[{"id":"vroom-meta-orchestrator","process_alive":true},{"id":"vroom-orchestrator","process_alive":true},{"id":"vroom-overseer","process_alive":true}]`)

	w, err := newWaker(m.home, wakeEvents, defaultWakeFallback, false)
	if err != nil {
		t.Fatal(err)
	}
	m.w, m.state = w, &sessionState{Sessions: map[string]sessionInfo{}, waker: w}
	return m
}

func (m *fakeMesh) write(name, content string) {
	m.t.Helper()
	path := filepath.Join(m.home, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		m.t.Fatal(err)
	}
}

func (m *fakeMesh) cycle(ctx context.Context) {
	m.w.cycle(ctx, m.state, map[string]supervisorHealth{}, nil, nil)
}

func (m *fakeMesh) beat(name string, at time.Time) {
	m.t.Helper()
	if err := m.w.store.Write(supervisorheartbeat.Record{ID: name, LastBeatUTC: at.UTC()}); err != nil {
		m.t.Fatal(err)
	}
}

// sent returns and forgets the supervisors that agm was asked to prompt.
func (m *fakeMesh) sent() []string {
	m.t.Helper()
	data, err := os.ReadFile(filepath.Join(m.home, "sent"))
	if err != nil {
		m.t.Fatal(err)
	}
	m.write("sent", "")
	return strings.Fields(string(data))
}

func (m *fakeMesh) expectSent(when string, want ...string) {
	m.t.Helper()
	if got := m.sent(); !slices.Equal(got, want) {
		m.t.Fatalf("%s: prompted %v, want %v", when, got, want)
	}
}

func (m *fakeMesh) trailKinds() map[string]int {
	kinds := map[string]int{}
	for _, rec := range readTrailRecords(m.t, m.home) {
		kinds[rec.Kind]++
	}
	return kinds
}

const (
	claudeSup = "vroom-meta-orchestrator"
	codexSup  = "vroom-orchestrator"
	agySup    = "vroom-overseer"
)

// One failing `agm session list` makes every live supervisor look dead, and agm
// then refuses to create the sessions that still exist.
func TestFailedLivenessCheckDoesNotLoseSessions(t *testing.T) {
	const exists = "session already exists. Use a different name"
	m := newFakeMesh(t)
	recorded := map[string]sessionInfo{claudeSup: {Name: claudeSup}, codexSup: {Name: codexSup}, agySup: {Name: agySup, LoopSent: true}}
	reset := func(w *waker) {
		m.state.waker, m.state.Sessions = w, maps.Clone(recorded)
	}
	m.write("list-fails", "")
	m.write("new-error", exists)

	reset(m.w)
	ensureSessions(t.Context(), m.home, m.state, defaultSupervisorModel)
	m.cycle(t.Context())
	m.expectSent("after a failed check", claudeSup, codexSup)
	if kinds := m.trailKinds(); kinds["dispatch.supervisor_keeps_loop"] != 1 {
		t.Fatalf("only %s runs a /loop, trail = %v", agySup, kinds)
	}

	// Any other refusal does not show that the old session, and so its /loop,
	// is still there.
	m.write("new-error", "tmux: server exited unexpectedly")
	reset(m.w)
	ensureSessions(t.Context(), m.home, m.state, defaultSupervisorModel)
	if _, ok := m.state.Sessions[agySup]; ok || len(m.state.Sessions) != 2 {
		t.Fatalf("sessions after a failed create = %v", m.state.Sessions)
	}

	// On the clock a supervisor ticks without the dispatcher, and nothing changes.
	reset(nil)
	ensureSessions(t.Context(), m.home, m.state, defaultSupervisorModel)
	if len(m.state.Sessions) != 0 {
		t.Fatalf("clock mode kept %v", m.state.Sessions)
	}
}

func TestUnrecordedSessionIsAdoptedOnlyWhenItStopsTicking(t *testing.T) {
	m := newFakeMesh(t)
	dead := map[string]supervisorHealth{codexSup: healthDead, agySup: healthDead}
	cycles := func(n int) {
		for range n {
			m.w.cycle(t.Context(), m.state, dead, nil, nil)
		}
	}
	// Its own /loop keeps the heartbeat moving.
	for i := range 3 {
		m.beat(claudeSup, time.Now().Add(time.Duration(i)*time.Second))
		cycles(strayQuietCycles)
	}
	// A turn or a dialog is not an idle composer.
	for _, pane := range []string{"✻ Working… (esc to interrupt)\n" + idleClaude, "Do you trust this folder?\n1. Yes", ""} {
		m.write("pane", pane)
		cycles(2 * strayQuietCycles)
	}
	m.expectSent("while it may be ticking by itself")

	m.write("pane", idleClaude)
	cycles(strayQuietCycles - 1)
	m.expectSent("before it was quiet for long enough")
	cycles(1)
	m.expectSent("once it sat idle", claudeSup)
	if info, ok := loadState(m.home).Sessions[claudeSup]; !ok || info.LoopSent {
		t.Fatalf("adoption not recorded: %+v, %v", info, ok)
	}
	kinds := m.trailKinds()
	if kinds["dispatch.supervisor_unrecorded"] != 1 || kinds["dispatch.supervisor_adopted"] != 1 || kinds["dispatch.supervisor_keeps_loop"] != 0 {
		t.Fatalf("trail = %v", kinds)
	}
}

// agm runs its sessions on ~/.agm/agm.sock when AGM_TMUX_SOCKET is unset.
func TestIdleHeartbeatIsRefreshedOnAGMsDefaultSocket(t *testing.T) {
	m := newFakeMesh(t)
	m.state.Sessions[codexSup] = sessionInfo{Name: codexSup}
	m.cycle(t.Context())
	m.expectSent("first cycle", codexSup)
	m.beat(codexSup, time.Now().Add(time.Millisecond))
	time.Sleep(2 * time.Millisecond)
	m.cycle(t.Context()) // acknowledged
	old := time.Now().Add(-2 * time.Minute)
	m.beat(codexSup, old)
	m.cycle(t.Context())
	record, err := m.w.store.Read(codexSup)
	if err != nil || time.Since(record.LastBeatUTC) > time.Minute {
		t.Fatalf("idle heartbeat not refreshed: %+v, %v", record, err)
	}
}

func TestQueuedWakeBlocksFurtherWakesUntilItLeavesTheQueue(t *testing.T) {
	const held = "=== Message Queue Summary ===\n\n  Pending:   1\n\n=== Messages (queued) ===\n\n" +
		"⏳ 1-vroom-dispatch-001  vroom-dispatch → vroom-overseer  [medium]  30s ago\n           [From: vroom-dispatch\n"
	m := newFakeMesh(t)
	m.state.Sessions[agySup] = sessionInfo{Name: agySup}
	m.write("on-send", sendQueued)
	m.beat(agySup, time.Now().Add(-time.Hour))
	m.cycle(t.Context())
	m.expectSent("first cycle", agySup)

	m.write("queue", held)
	for range 5 {
		ageLastWake(m.w.roles[agySup], time.Hour)
		m.cycle(t.Context())
	}
	m.expectSent("while agm holds the wake")
	if record, err := m.w.store.Read(agySup); err != nil || time.Since(record.LastBeatUTC) < time.Hour {
		t.Fatalf("a stuck supervisor looks alive: %+v, %v", record, err)
	}

	// A restarted dispatcher finds the same wake waiting.
	w, err := newWaker(m.home, wakeEvents, defaultWakeFallback, false)
	if err != nil {
		t.Fatal(err)
	}
	m.w = w
	m.cycle(t.Context())
	m.expectSent("after a restart")

	m.write("queue", noQueue)
	m.cycle(t.Context())
	m.expectSent("after the queue let go of it", agySup)
}

// A failed look into the queue says nothing about what is in it, but it must not
// silence a supervisor for good either.
func TestUnreadableQueueHoldsADueWakeBackOnlyBriefly(t *testing.T) {
	m := newFakeMesh(t)
	m.state.Sessions[agySup] = sessionInfo{Name: agySup}
	m.write("on-send", sendQueued)
	m.beat(agySup, time.Now().Add(-time.Hour))
	m.cycle(t.Context())
	m.expectSent("first cycle", agySup)

	dueAgain := func() {
		ageLastWake(m.w.roles[agySup], time.Hour)
		m.cycle(t.Context())
	}
	for range 2 { // each time the queue is readable again, the count starts over
		m.write("queue", "agm is busy")
		for range wakeProbeFailureLimit - 1 {
			dueAgain()
		}
		m.expectSent("while the queue cannot be read")
		m.write("queue", noQueue)
		dueAgain()
		m.expectSent("once the queue is known to be empty", agySup)
	}

	m.write("queue", "agm is busy")
	for range wakeProbeFailureLimit {
		dueAgain()
	}
	m.expectSent("after three failed looks", agySup)
}

// agm can fail, or be cut off, after the prompt reached the session.
func TestWakeThatMayHaveArrivedIsNotRepeatedAtOnce(t *testing.T) {
	for name, onSend := range map[string]string{
		"bookkeeping failed after delivery": sendOK + "; exit 1",
		"tmux did not confirm the submit":   "echo 'prompt submission acknowledgement is uncertain: timeout' >&2; exit 1",
	} {
		t.Run(name, func(t *testing.T) {
			m := newFakeMesh(t)
			m.state.Sessions[agySup] = sessionInfo{Name: agySup}
			m.write("on-send", onSend)
			m.cycle(t.Context())
			m.cycle(t.Context())
			m.expectSent("two cycles", agySup)
		})
	}
	m := newFakeMesh(t)
	m.state.Sessions[agySup] = sessionInfo{Name: agySup}
	m.write("on-send", "echo 'session not ready' >&2; exit 1")
	m.cycle(t.Context())
	m.cycle(t.Context())
	m.expectSent("refused sends stay due", agySup, agySup)
}

func TestWakeInterruptedAfterSendIsNotRepeated(t *testing.T) {
	m := newFakeMesh(t)
	m.state.Sessions[agySup] = sessionInfo{Name: agySup}
	m.write("on-send", "exec sleep 60")

	// The provider appends the recipient before waiting for metadata.
	// Cancel only once the send happened, regardless of probe startup time.
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.cycle(ctx)
	}()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	var startupErr error
awaitSend:
	for {
		select {
		case <-ctx.Done():
			startupErr = ctx.Err()
			break awaitSend
		case <-done:
			t.Fatal("cycle ended before the interrupted send")
		case <-tick.C:
			sent, err := os.ReadFile(filepath.Join(m.home, "sent"))
			if err != nil {
				startupErr = err
				break awaitSend
			}
			if strings.HasSuffix(string(sent), "\n") {
				break awaitSend
			}
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cycle did not return after caller cancellation")
	}
	if startupErr != nil {
		t.Fatalf("waiting for the first send: %v", startupErr)
	}

	// Let an incorrect retry finish immediately so it is visible in the log.
	m.write("on-send", sendOK)
	m.cycle(t.Context())
	m.expectSent("after an interrupted send and a fresh cycle", agySup)
}

func TestUnreadableTmuxDoesNotEndWorkers(t *testing.T) {
	src := watchedSources(wakeEpoch)
	r := newWakeRig(t, 90*time.Second, 30*time.Minute)
	orchestrator := supervisorNamed(t, codexSup)
	look := func(status string) {
		for i := range src.workers {
			src.workers[i].Status = status
		}
		s, err := snapshotFor(orchestrator, src)
		if (err != nil) != (status == "unknown") {
			t.Fatalf("status %q: %v", status, err)
		}
		if d := r.step(s); slices.Contains(d.changes, "worker-between "+workerEnded) {
			t.Fatalf("a live worker was reported as ended: %v", d.changes)
		}
	}
	for _, status := range []string{"active", "active", "unknown", "unknown", "active", "active", "active", "active"} {
		look(status)
	}
}

func TestPromptQueuedMatchesSenderAndRecipient(t *testing.T) {
	orig := flowProbeOutput
	t.Cleanup(func() { flowProbeOutput = orig })
	answer := func(out string, err error) {
		flowProbeOutput = func(context.Context, string, ...string) ([]byte, error) { return []byte(out), err }
	}
	for name, tc := range map[string]struct {
		line string
		want bool
	}{
		"ours":           {"⏳ 1-x-001  vroom-dispatch → vroom-overseer  [medium]  1s ago", true},
		"longer name":    {"⏳ 1-x-001  vroom-dispatch → vroom-overseer-2  [medium]  1s ago", false},
		"another sender": {"⏳ 1-x-001  not-vroom-dispatch → vroom-overseer  [medium]  1s ago", false},
		"quoted text":    {"           ⏳ 1  vroom-dispatch → vroom-overseer  [medium]", false},
	} {
		answer("  Pending:   1\n\n"+tc.line+"\n", nil)
		if got, err := promptQueued(t.Context(), agySup); err != nil || got != tc.want {
			t.Errorf("%s: %v, %v; want %v", name, got, err, tc.want)
		}
	}
	other := "⏳ 1-x-001  someone → else  [medium]  1s ago\n"
	answer("  Pending:   1200\n\n"+strings.Repeat(other, queueListLimit), nil)
	if _, err := promptQueued(t.Context(), agySup); err == nil {
		t.Error("a list that was cut off read as proof that the prompt is gone")
	}
	answer("something else", nil)
	if _, err := promptQueued(t.Context(), agySup); err == nil {
		t.Error("unrecognized output read as an empty queue")
	}
	answer("", errors.New("exit status 1"))
	if _, err := promptQueued(t.Context(), agySup); err == nil {
		t.Error("failed look read as an empty queue")
	}
}

// cmd/ cannot import agm/internal, so the texts and the path that the wakes
// depend on are pinned to agm's source.
func TestWakeReadsWhatAGMWrites(t *testing.T) {
	for path, wants := range map[string][]string{
		"../../agm/cmd/agm/send_msg.go":             {`"⏳ Queued to '%s' (`, `"✓ Sent to '%s' from`},
		"../../agm/cmd/agm/queue_cmd.go":            {`"  Pending:   %d\n"`, `"%s %-8s  %s → %s  [%s]  %s ago\n"`, `return "⏳"`},
		"../../agm/internal/tmux/enter_reliable.go": {`"prompt submission acknowledgement is uncertain: %v"`},
		"../../agm/internal/tmux/socket.go":         {`os.Getenv("AGM_TMUX_SOCKET")`, `filepath.Join(home, ".agm", "agm.sock")`},
		"../../agm/internal/ops/session_health.go":  {`computeStatuses(manifests, ctx.Tmux)`},
		"../../agm/internal/ops/session_list.go":    {`statuses[m.Name] = "unknown"`},
	} {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range wants {
			if !strings.Contains(string(source), want) {
				t.Errorf("%s no longer contains %s", path, want)
			}
		}
	}
}

// ageLastWake makes the last wake d older, as if that much time had passed.
func ageLastWake(r *roleWake, d time.Duration) {
	r.lastWake = r.lastWake.Add(-d)
}
