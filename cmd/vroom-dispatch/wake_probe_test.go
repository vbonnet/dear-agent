package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/supervisorheartbeat"
	"github.com/vbonnet/dear-agent/pkg/vroom/escalation"
	vroomsupervisor "github.com/vbonnet/dear-agent/pkg/vroom/supervisor"
)

func supervisorNamed(t *testing.T, name string) supervisor {
	t.Helper()
	i := slices.IndexFunc(supervisors, func(s supervisor) bool { return s.Name == name })
	if i < 0 {
		t.Fatalf("no supervisor %q", name)
	}
	return supervisors[i]
}

func TestNewWakerValidatesFlags(t *testing.T) {
	if w, err := newWaker(t.TempDir(), wakeClock, 0, true); w != nil || err != nil {
		t.Fatalf("clock mode = %v, %v; want the nil waker", w, err)
	}
	for name, tc := range map[string]struct {
		mode     string
		fallback time.Duration
		bootOnly bool
	}{
		"unknown mode":                   {"cron", time.Hour, false},
		"nobody left to wake them":       {wakeEvents, time.Hour, true},
		"fallback faster than the clock": {wakeEvents, time.Minute, false},
	} {
		if _, err := newWaker(t.TempDir(), tc.mode, tc.fallback, tc.bootOnly); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// watchedSources is a cycle in which every source has something to say.
func watchedSources(now time.Time) wakeSources {
	src := wakeSources{
		now:   now,
		beads: []readyBead{{ID: "ce-1.2", Priority: 1}, {ID: "ce-3", Priority: 2}, {ID: "ce-4", Priority: 3}},
		workers: []healthEntry{
			{Name: "worker-ce-1-2", Status: "active", State: "WORKING", TimeSinceLastUpdate: "4m"},
			{Name: "worker-blocked", Status: "active", State: "PERMISSION_PROMPT", TimeSinceLastUpdate: "1m"},
			{Name: "worker-quiet", Status: "active", State: "WORKING", TimeSinceLastUpdate: "31m"},
			{Name: "worker-between", Status: "active", State: "DONE", TimeSinceLastUpdate: "20s"},
			{Name: "worker-finished", Status: "active", State: "DONE", TimeSinceLastUpdate: "3m"},
			{Name: "worker-gone", Status: "stopped", State: "WORKING", TimeSinceLastUpdate: "2h"},
			{Name: "someones-session", Status: "active", State: "PERMISSION_PROMPT"},
		},
		escalations: []*escalation.Escalation{
			{ID: "esc-orch", CurrentKind: escalation.NodeVROOMOrchestrator},
			{ID: "esc-trio", CurrentKind: escalation.NodeVROOMOverseer, CurrentSessionID: escalation.VROOMTrioSessionID},
			{ID: "esc-human", CurrentKind: escalation.NodeHuman},
		},
		pressure: map[string]string{"disk pressure": "is critical"},
		liveness: map[string]supervisorLiveness{},
		records:  map[string]*supervisorheartbeat.Record{},
	}
	for _, sup := range supervisors {
		src.liveness[sup.Name] = supervisorLiveness{ID: sup.Name, ProcessAlive: true}
		src.records[sup.Name] = &supervisorheartbeat.Record{ID: sup.Name, LastBeatUTC: now.Add(-time.Minute)}
	}
	src.records["vroom-overseer"].LastBeatUTC = now.Add(-6 * time.Minute)
	return src
}

func TestSnapshotHoldsOnlyWhatTheRoleActsOn(t *testing.T) {
	src := watchedSources(wakeEpoch)
	for name, want := range map[string]wakeSnapshot{
		"vroom-meta-orchestrator": {facts: map[string]string{
			"ce-1.2": "is ready at P1", "ce-3": "is ready at P2", "ce-4": "is ready at P3",
			"escalation esc-trio": "is waiting for you", "vroom-overseer": "has a stale heartbeat",
		}},
		"vroom-orchestrator": {
			facts: map[string]string{
				"ce-1.2": "is ready at P1", "ce-3": "is ready at P2",
				"escalation esc-orch": "is waiting for you", "escalation esc-trio": "is waiting for you",
				"vroom-overseer": "has a stale heartbeat", "worker-blocked": "is waiting on a prompt",
				"worker-quiet": "has shown no activity for 30m", "worker-finished": "finished its turn",
				"worker-gone": "is offline",
			},
			workers: map[string]bool{
				"worker-ce-1-2": true, "worker-blocked": true, "worker-quiet": true, "worker-between": true, "worker-finished": true,
			},
			backlog: 1, // ce-3: ce-1.2 has its worker and P3 is below the dispatcher's ceiling
		},
		"vroom-overseer": {facts: map[string]string{
			"escalation esc-trio": "is waiting for you", "worker-blocked": "is waiting on a prompt", "disk pressure": "is critical",
		}},
	} {
		got, err := snapshotFor(supervisorNamed(t, name), src)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !maps.Equal(got.facts, want.facts) || !maps.Equal(got.workers, want.workers) || got.backlog != want.backlog {
			t.Errorf("%s snapshot = %+v\nwant %+v", name, *got, want)
		}
	}
}

func TestFailedProbeBlindsOnlyTheRolesThatUseIt(t *testing.T) {
	broken := errors.New("broken")
	for name, tc := range map[string]struct {
		breakIt func(*wakeSources)
		blind   []string
	}{
		"beads":       {func(s *wakeSources) { s.beadsErr = broken }, []string{"vroom-meta-orchestrator", "vroom-orchestrator"}},
		"workers":     {func(s *wakeSources) { s.workersErr = broken }, []string{"vroom-orchestrator", "vroom-overseer"}},
		"pressure":    {func(s *wakeSources) { s.pressureErr = broken }, []string{"vroom-overseer"}},
		"escalations": {func(s *wakeSources) { s.escalationsErr = broken }, []string{"vroom-meta-orchestrator", "vroom-orchestrator", "vroom-overseer"}},
		"unverifiable process": {func(s *wakeSources) {
			s.liveness["vroom-orchestrator"] = supervisorLiveness{Reason: "process liveness unverified: tmux timed out"}
		}, []string{"vroom-orchestrator"}},
		"tmux out of agm's sight": {func(s *wakeSources) {
			for i := range s.workers {
				s.workers[i].Status = "unknown"
			}
		}, []string{"vroom-orchestrator", "vroom-overseer"}},
		"zombie is an answer": {func(s *wakeSources) {
			s.liveness["vroom-orchestrator"] = supervisorLiveness{Zombie: true, Reason: "ZOMBIE"}
		}, nil},
	} {
		src := watchedSources(wakeEpoch)
		tc.breakIt(&src)
		var blind []string
		for _, sup := range supervisors {
			if _, err := snapshotFor(sup, src); err != nil {
				blind = append(blind, sup.Name)
			}
		}
		if !slices.Equal(blind, tc.blind) {
			t.Errorf("%s: blind roles = %v, want %v", name, blind, tc.blind)
		}
	}
}

func TestPendingEscalationsReadsAGMsStore(t *testing.T) {
	home := t.TempDir()
	if got, err := pendingEscalations(t.Context(), home); err != nil || len(got) != 0 {
		t.Fatalf("host without escalations = %v, %v", got, err)
	}
	store, err := escalation.NewFileStore(filepath.Join(home, ".agm", "escalation", "store"))
	if err != nil {
		t.Fatal(err)
	}
	for id, phase := range map[string]escalation.Phase{"open-1": escalation.PhaseRouted, "done-1": escalation.PhaseAnswered} {
		if err := store.Create(t.Context(), &escalation.Escalation{ID: id, Phase: phase, CurrentKind: escalation.NodeVROOMOverseer}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := pendingEscalations(t.Context(), home)
	if err != nil || len(got) != 1 || got[0].ID != "open-1" {
		t.Fatalf("pending = %+v, %v", got, err)
	}
}

func TestHostPressureReadsThisHost(t *testing.T) {
	got, err := hostPressure(t.Context())
	if err != nil {
		t.Skipf("no resource probe on this platform: %v", err)
	}
	if got["disk pressure"] == "" || got["memory pressure"] == "" {
		t.Fatalf("host pressure = %v", got)
	}
	if criticalOrNot(vroomsupervisor.PressureWarn) != "is below critical" || criticalOrNot(vroomsupervisor.PressureEmergency) != "is critical" {
		t.Fatal("pressure levels are split at the wrong point")
	}
}

func TestWakePromptAsksForOneTick(t *testing.T) {
	sup := supervisorNamed(t, "vroom-orchestrator")
	prompt := buildWakePrompt(sup, wakeDecision{reason: wakeChanged, changes: []string{"ce-1 is ready at P1", "worker-2 ended"}}, defaultWakeFallback)
	for _, want := range []string{"VROOM wake (changed: ce-1 is ready at P1; worker-2 ended).", sup.TickPrompt, "do not start a /loop", "every 30m0s"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("wake prompt lacks %q: %s", want, prompt)
		}
	}
	if strings.HasPrefix(prompt, "/") || strings.Contains(prompt, "\n") {
		t.Errorf("wake prompt must be one plain line: %q", prompt)
	}
}

// TestCycleDrivesOnlyLoopFreeSessions runs whole cycles against fake probes and
// a real heartbeat store.
func TestCycleDrivesOnlyLoopFreeSessions(t *testing.T) {
	origProbe, origPane, origSend, origPressure := flowProbeOutput, captureWakePane, sendWake, hostPressure
	t.Cleanup(func() {
		flowProbeOutput, captureWakePane, sendWake, hostPressure = origProbe, origPane, origSend, origPressure
	})
	pane := "ready"
	captureWakePane = func(context.Context, string, string) (string, error) { return pane, nil }
	hostPressure = func(context.Context) (map[string]string, error) { return map[string]string{}, nil }
	flowProbeOutput = func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch {
		case name == "bd":
			return []byte(`[]`), nil
		case slices.Contains(args, "queue"):
			return []byte(noQueue), nil
		}
		rows := []supervisorLiveness{}
		for _, sup := range supervisors {
			rows = append(rows, supervisorLiveness{ID: sup.Name, ProcessAlive: true})
		}
		out, err := json.Marshal(rows)
		return out, errors.Join(err, errors.New("exit status 3")) // agm exits non-zero while still answering
	}
	var sent []string
	var sendErr error
	sendWake = func(_ context.Context, sup supervisor, _ string) (wakeDelivery, error) {
		if sendErr != nil {
			return wakeNotDelivered, sendErr
		}
		sent = append(sent, sup.Name)
		return wakeDelivered, nil
	}

	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".agm", "vroom"), 0o700); err != nil {
		t.Fatal(err)
	}
	w, err := newWaker(home, wakeEvents, defaultWakeFallback, false)
	if err != nil {
		t.Fatal(err)
	}
	const driven, looping, dead = "vroom-orchestrator", "vroom-meta-orchestrator", "vroom-overseer"
	state := &sessionState{Sessions: map[string]sessionInfo{driven: {Name: driven}, looping: {Name: looping, LoopSent: true}, dead: {Name: dead}}}
	health := map[string]supervisorHealth{driven: healthAlive, looping: healthAlive, dead: healthDead}
	cycle := func() { w.cycle(t.Context(), state, health, nil, nil) }

	sendErr = errors.New("busy")
	cycle()
	if w.roles[driven].awaitingAck {
		t.Fatal("a refused send counted as delivered")
	}
	sendErr = nil
	cycle()
	if !slices.Equal(sent, []string{driven}) {
		t.Fatalf("woken = %v, want only %s", sent, driven)
	}

	// The supervisor answers; later the idle record is refreshed with its own
	// identity fields intact.
	record := supervisorheartbeat.Record{
		ID: driven, PrimaryFor: "vroom-overseer", TertiaryFor: "vroom-meta-orchestrator",
		LastBeatUTC: time.Now().UTC().Add(time.Millisecond), PID: 42, TmuxSession: "their-pane",
	}
	if err := w.store.Write(record); err != nil {
		t.Fatal(err)
	}
	cycle()
	if w.roles[driven].awaitingAck {
		t.Fatal("the supervisor's heartbeat did not acknowledge the wake")
	}
	record.LastBeatUTC = time.Now().UTC().Add(-2 * time.Minute)
	if err := w.store.Write(record); err != nil {
		t.Fatal(err)
	}
	for _, pane = range []string{"✻ Working… (Esc to interrupt)", "⠹ Generating..."} {
		cycle()
		if got, _ := w.store.Read(driven); !got.LastBeatUTC.Equal(record.LastBeatUTC) {
			t.Fatalf("heartbeat refreshed while a turn was running: %q", pane)
		}
	}
	pane = "ready"
	cycle()
	got, err := w.store.Read(driven)
	if err != nil || time.Since(got.LastBeatUTC) > time.Minute {
		t.Fatalf("idle heartbeat not refreshed: %+v, %v", got, err)
	}
	got.LastBeatUTC = record.LastBeatUTC
	if *got != record {
		t.Fatalf("refresh changed the record: %+v, want %+v", *got, record)
	}

	kinds := map[string]int{}
	for _, rec := range readTrailRecords(t, home) {
		kinds[rec.Kind]++
	}
	want := map[string]int{"dispatch.supervisor_wake_failed": 1, "dispatch.supervisor_woken": 1, "dispatch.supervisor_keeps_loop": 1}
	if !maps.Equal(kinds, want) {
		t.Fatalf("trail = %v, want %v", kinds, want)
	}
}

// TestSwitchingModesHandsTheTickOver pins that a loop-free session is left
// alone in events mode and gets its /loop back on the clock.
func TestSwitchingModesHandsTheTickOver(t *testing.T) {
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "sent")
	t.Setenv("AGM_ARGV_LOG", log)
	writeFakeAGM(t, bin, `case "$2" in list) echo vroom-meta-orchestrator; echo vroom-orchestrator; echo vroom-overseer;; msg) printf '%s\n' "$*" >> "$AGM_ARGV_LOG";; esac`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	home := t.TempDir()
	events, err := newWaker(home, wakeEvents, defaultWakeFallback, false)
	if err != nil {
		t.Fatal(err)
	}
	state := &sessionState{Sessions: map[string]sessionInfo{}}
	for _, sup := range supervisors {
		state.Sessions[sup.Name] = sessionInfo{Name: sup.Name}
	}

	state.waker = events
	ensureSessions(t.Context(), home, state, defaultSupervisorModel)
	if data, err := os.ReadFile(log); err == nil {
		t.Fatalf("events mode sent %s", data)
	}
	state.waker = nil
	ensureSessions(t.Context(), home, state, defaultSupervisorModel)
	data, err := os.ReadFile(log)
	if err != nil || strings.Count(string(data), "/loop ") != len(supervisors) {
		t.Fatalf("clock mode sent %q, %v; want one /loop each", data, err)
	}
	for name, info := range state.Sessions {
		if !info.LoopSent {
			t.Errorf("%s not recorded as looping", name)
		}
	}
}

func TestBootPromptSaysWhatWillMakeItTick(t *testing.T) {
	bin, log := t.TempDir(), filepath.Join(t.TempDir(), "sent")
	t.Setenv("AGM_ARGV_LOG", log)
	writeFakeAGM(t, bin, `printf '%s\n' "$*" > "$AGM_ARGV_LOG"`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	home := t.TempDir()
	installSkills(home)
	for _, eventWakes := range []bool{false, true} {
		sendBootPrompt(home, supervisorNamed(t, "vroom-overseer"), eventWakes)
		data, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(data), "a /loop command\nwill be sent"); got == eventWakes {
			t.Errorf("eventWakes=%v: announces a /loop = %v", eventWakes, got)
		}
		if got := strings.Contains(string(data), "Never start a /loop of your own."); got != eventWakes {
			t.Errorf("eventWakes=%v: forbids a /loop = %v", eventWakes, got)
		}
	}
}
