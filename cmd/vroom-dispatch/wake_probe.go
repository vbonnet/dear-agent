package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/internal/supervisorheartbeat"
	"github.com/vbonnet/dear-agent/pkg/vroom/escalation"
	vroomsupervisor "github.com/vbonnet/dear-agent/pkg/vroom/supervisor"
)

const (
	wakeSendTimeout = time.Minute

	// peerStaleAfter matches the default of `agm supervisor status --stale-after`,
	// which is what a woken peer will see when it looks.
	peerStaleAfter = 5 * time.Minute

	// settledAfter separates a worker that finished from one between two turns.
	settledAfter = 2 * time.Minute

	// maxDispatchPriority mirrors the -max-priority default of
	// vroom-dispatch-direct: the Orchestrator cannot place anything below P2.
	maxDispatchPriority = 2
)

// workerQuietTiers are the no-activity points the Orchestrator role acts on.
var workerQuietTiers = []time.Duration{45 * time.Minute, 30 * time.Minute, 15 * time.Minute}

// waker drives supervisors in events mode. A nil *waker means clock mode.
type waker struct {
	home     string
	store    supervisorheartbeat.Store
	fallback time.Duration
	roles    map[string]*roleWake
	skipped  map[string]bool // sessions left alone because this process did not start them loop-free
}

// newWaker validates the -wake flags. It returns nil in clock mode.
func newWaker(home, mode string, fallback time.Duration, bootOnly bool) (*waker, error) {
	switch mode {
	case wakeClock:
		return nil, nil //nolint:nilnil // nil is the documented clock-mode value
	case wakeEvents:
	default:
		return nil, fmt.Errorf("-wake must be %s or %s, got %q", wakeClock, wakeEvents, mode)
	}
	if bootOnly {
		return nil, errors.New("-wake=events needs the dispatcher to stay running, so it cannot be combined with -boot-only")
	}
	w := &waker{
		home:     home,
		store:    supervisorheartbeat.New(filepath.Join(home, ".agm", "supervisors")),
		fallback: fallback,
		roles:    map[string]*roleWake{},
		skipped:  map[string]bool{},
	}
	for _, sup := range supervisors {
		if fallback < sup.TickInterval {
			return nil, fmt.Errorf("-wake-fallback %s is shorter than %s's %s clock interval", fallback, sup.Name, sup.TickInterval)
		}
		w.roles[sup.Name] = newRoleWake(sup.TickInterval, fallback)
	}
	return w, nil
}

// mode is what sessions.json records: empty on the clock, as it always was.
func (w *waker) mode() string {
	if w == nil {
		return ""
	}
	return wakeEvents
}

// cycle runs once per health check, after dead supervisors were dealt with.
func (w *waker) cycle(ctx context.Context, state *sessionState, health map[string]supervisorHealth, workers []healthEntry, workersErr error) {
	if w == nil {
		return
	}
	src := w.gather(ctx, workers, workersErr)
	for _, sup := range supervisors {
		if health[sup.Name] == healthDead || health[sup.Name] == healthAuthFailed {
			w.roles[sup.Name] = newRoleWake(sup.TickInterval, w.fallback)
			continue
		}
		// A session with a running /loop must not be driven twice, and one that
		// is not in our state may have one.
		if info, ours := state.Sessions[sup.Name]; !ours || info.LoopSent {
			if !w.skipped[sup.Name] {
				w.skipped[sup.Name] = true
				fmt.Printf("[%s] keeps its own /loop clock; archive the session to move it to event wakes\n", sup.Name)
				writeTrail(w.home, "dispatch.supervisor_keeps_loop", map[string]any{"supervisor": sup.Name})
			}
			continue
		}
		w.drive(ctx, sup, src)
	}
}

func (w *waker) drive(ctx context.Context, sup supervisor, src wakeSources) {
	role := w.roles[sup.Name]
	snapshot, err := snapshotFor(sup, src)
	if err != nil && role.probeFailures == 0 {
		fmt.Fprintf(os.Stderr, "[%s] cannot look for changes: %v\n", sup.Name, err)
		writeTrail(w.home, "dispatch.wake_probe_failed", map[string]any{"supervisor": sup.Name, "error": err.Error()})
	}

	// Heartbeats are wall-clock instants from another process, so drop the
	// monotonic reading: it stops while a laptop sleeps.
	now := time.Now().UTC().Round(0)
	o := wakeObservation{now: now, snapshot: snapshot}
	record := src.records[sup.Name]
	if record != nil {
		o.beat = record.LastBeatUTC
	}
	o.idle = src.liveness[sup.Name].ProcessAlive && !supervisorTurnRunning(sup.Name)

	d := role.decide(o)
	switch {
	case d.reason != wakeNone:
		w.wake(ctx, sup, role, now, d)
	case d.refreshBeat:
		// Only the timestamp moves: who the supervisor is and the tmux session
		// its process is checked in stay as it reported them.
		record.LastBeatUTC = now
		if err := w.store.Write(*record); err != nil {
			fmt.Fprintf(os.Stderr, "[%s] refresh idle heartbeat: %v\n", sup.Name, err)
		}
	}
}

func (w *waker) wake(ctx context.Context, sup supervisor, role *roleWake, now time.Time, d wakeDecision) {
	payload := map[string]any{"supervisor": sup.Name, "reason": string(d.reason)}
	if len(d.changes) > 0 {
		payload["changes"] = d.changes
	}
	if !role.lastWake.IsZero() {
		payload["since_last_wake"] = now.Sub(role.lastWake).Round(time.Second).String()
	}
	if err := sendWake(ctx, sup, buildWakePrompt(sup, d, w.fallback)); err != nil {
		// Not delivered: the wake stays due and is retried next cycle, and with
		// a wake due the heartbeat is not refreshed.
		payload["error"] = err.Error()
		writeTrail(w.home, "dispatch.supervisor_wake_failed", payload)
		fmt.Fprintf(os.Stderr, "[%s] wake failed: %v\n", sup.Name, err)
		return
	}
	role.delivered(now, d.reason)
	writeTrail(w.home, "dispatch.supervisor_woken", payload)
	fmt.Printf("[%s] woken (%s) %s\n", sup.Name, d.reason, strings.Join(d.changes, "; "))
}

// buildWakePrompt asks for exactly one tick. Changes name ids and states only,
// never titles or message text, so nothing written elsewhere is quoted into a
// supervisor's prompt.
func buildWakePrompt(sup supervisor, d wakeDecision, fallback time.Duration) string {
	why := string(d.reason)
	if len(d.changes) > 0 {
		why += ": " + strings.Join(d.changes, "; ")
	}
	return fmt.Sprintf("VROOM wake (%s). %s Then end your turn: do not start a /loop or schedule another tick, "+
		"because vroom-dispatch wakes you when something you act on changes and at least every %s. "+
		"If a step fails, report it and finish the turn normally. Report a brief summary when done.",
		why, sup.TickPrompt, fallback)
}

// sendWake hands one tick prompt to a supervisor. agm refuses or durably queues
// it when the session is busy. Overridable in tests.
var sendWake = func(parent context.Context, sup supervisor, prompt string) error {
	ctx, cancel := context.WithTimeout(parent, wakeSendTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "agm", "send", "msg", sup.Name,
		"--sender", "vroom-dispatch",
		"--autonomous",
		"--prompt", prompt)
	cmd.Env = scrubAPIKey(os.Environ())
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("agm send msg: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

// supervisorTurnRunning reports whether the harness shows a turn in progress, by
// the two signs agm itself uses: the interrupt hint and a braille spinner. A pane
// that cannot be read counts as running, so it is never vouched for.
func supervisorTurnRunning(name string) bool {
	content, err := captureSupervisorPane(name)
	if err != nil {
		return true
	}
	recent := strings.Join(recentSupervisorPaneLines(content), "\n")
	return strings.Contains(recent, "esc to interrupt") || strings.ContainsAny(recent, "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
}

type readyBead struct {
	ID       string `json:"id"`
	Priority int    `json:"priority"`
}

// supervisorLiveness is the part of an `agm supervisor status --json` row that
// says whether the harness process is really there.
type supervisorLiveness struct {
	ID           string `json:"id"`
	ProcessAlive bool   `json:"process_alive"`
	Zombie       bool   `json:"zombie"`
	Missing      bool   `json:"missing"`
	Reason       string `json:"reason"`
}

// wakeSources is one cycle's reading of everything the roles watch. Each source
// carries its own error so that a failure blinds only the roles that use it.
type wakeSources struct {
	now            time.Time
	beads          []readyBead
	beadsErr       error
	workers        []healthEntry
	workersErr     error
	escalations    []*escalation.Escalation
	escalationsErr error
	pressure       map[string]string
	pressureErr    error
	liveness       map[string]supervisorLiveness
	livenessErr    error
	records        map[string]*supervisorheartbeat.Record
}

func (w *waker) gather(ctx context.Context, workers []healthEntry, workersErr error) wakeSources {
	src := wakeSources{
		now:        time.Now().UTC().Round(0),
		workers:    workers,
		workersErr: workersErr,
		records:    map[string]*supervisorheartbeat.Record{},
	}
	src.beads, src.beadsErr = queryReadyBeads(ctx, w.home)
	src.escalations, src.escalationsErr = pendingEscalations(ctx, w.home)
	src.pressure, src.pressureErr = hostPressure(ctx)
	src.liveness, src.livenessErr = supervisorProcesses(ctx)
	for _, sup := range supervisors {
		// An unreadable record is reported by classifySupervisor; here it counts
		// as no heartbeat.
		if record, err := w.store.Read(sup.Name); err == nil {
			src.records[sup.Name] = record
		}
	}
	return src
}

func queryReadyBeads(parent context.Context, home string) ([]readyBead, error) {
	ctx, cancel := context.WithTimeout(parent, readyBeadsProbeTimeout)
	defer cancel()
	out, err := flowProbeOutput(ctx, "bd", "--db", filepath.Join(home, "beads", "context-engine", ".beads"), "ready", "--json")
	if err != nil {
		return nil, fmt.Errorf("bd ready: %w", err)
	}
	var beads []readyBead
	if err := json.Unmarshal(out, &beads); err != nil {
		return nil, fmt.Errorf("decode bd ready: %w", err)
	}
	return beads, nil
}

// pendingEscalations reads the store behind `agm escalate list --pending`.
func pendingEscalations(ctx context.Context, home string) ([]*escalation.Escalation, error) {
	dir := filepath.Join(home, ".agm", "escalation", "store")
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil, nil // nothing was ever escalated on this host
	}
	store, err := escalation.NewFileStore(dir)
	if err != nil {
		return nil, fmt.Errorf("open escalation store: %w", err)
	}
	return store.List(ctx, escalation.Filter{Pending: true})
}

// hostPressure measures the thresholds the Overseer pauses and resumes dispatch
// on. Overridable in tests.
var hostPressure = func(ctx context.Context) (map[string]string, error) {
	snap, err := vroomsupervisor.NewSysResourceProbe().Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("resource probe: %w", err)
	}
	disk, _ := vroomsupervisor.DiskAlertThresholds{}.Classify(snap)
	memory := vroomsupervisor.NewMemoryPressureMonitor(vroomsupervisor.MemoryPressureThresholds{}).Classify(snap)
	return map[string]string{"disk pressure": criticalOrNot(disk), "memory pressure": criticalOrNot(memory)}, nil
}

func criticalOrNot(level vroomsupervisor.PressureLevel) string {
	if level >= vroomsupervisor.PressureCritical {
		return "is critical"
	}
	return "is below critical"
}

// supervisorProcesses asks agm which supervisors have a live harness process.
// The long --stale-after keeps heartbeat age out of it: agm checks the process
// only for rows it considers fresh. agm exits non-zero to report a bad row, so
// the JSON decides whether the probe worked.
func supervisorProcesses(parent context.Context) (map[string]supervisorLiveness, error) {
	ctx, cancel := context.WithTimeout(parent, readyBeadsProbeTimeout)
	defer cancel()
	args := []string{"supervisor", "status", "--json", "--stale-after", "8760h"}
	for _, sup := range supervisors {
		args = append(args, sup.Name)
	}
	out, runErr := flowProbeOutput(ctx, "agm", args...)
	var rows []supervisorLiveness
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("agm supervisor status: %w", errors.Join(runErr, err))
	}
	byID := make(map[string]supervisorLiveness, len(rows))
	for _, row := range rows {
		byID[row.ID] = row
	}
	return byID, nil
}

// snapshotFor reduces one cycle's sources to what sup's role file has it act on.
// Host-local churn that needs no decision (a worker between turns, timestamps,
// falling queue length) is left out, and PR and deploy state is left to the
// fallback tick because reading it needs GitHub.
func snapshotFor(sup supervisor, src wakeSources) (*wakeSnapshot, error) {
	s := &wakeSnapshot{facts: map[string]string{}, workers: map[string]bool{}}
	errs := []error{src.escalationsErr, src.livenessErr, unverifiedProcess(src, sup.Name)}
	addMesh(s, sup, src)

	switch vroomsupervisor.Role(sup.Role) {
	case vroomsupervisor.RoleMetaOrchestrator:
		errs = append(errs, src.beadsErr)
		addReadyBeads(s, src.beads, false)
	case vroomsupervisor.RoleOrchestrator:
		errs = append(errs, src.beadsErr, src.workersErr)
		addWorkers(s, src.workers, true)
		addReadyBeads(s, src.beads, true)
	case vroomsupervisor.RoleOverseer:
		errs = append(errs, src.workersErr, src.pressureErr)
		addWorkers(s, src.workers, false)
		maps.Copy(s.facts, src.pressure)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return s, nil
}

// unverifiedProcess reports a supervisor whose harness process could not be
// checked. The dispatcher will not keep that supervisor's idle heartbeat fresh,
// so the role needs its clock back. A zombie or a missing record is an answer,
// not a failed look.
func unverifiedProcess(src wakeSources, name string) error {
	row := src.liveness[name]
	if row.ProcessAlive || row.Zombie || row.Missing || row.Reason == "" {
		return nil
	}
	return errors.New(row.Reason)
}

// addMesh adds what every role answers for: escalations it holds and peers that
// stopped ticking.
func addMesh(s *wakeSnapshot, sup supervisor, src wakeSources) {
	for _, e := range src.escalations {
		if e.CurrentSessionID == escalation.VROOMTrioSessionID || string(e.CurrentKind) == sup.Name {
			s.facts["escalation "+e.ID] = "is waiting for you"
		}
	}
	for _, peer := range supervisors {
		record := src.records[peer.Name]
		if peer.Name != sup.Name && (record == nil || src.now.Sub(record.LastBeatUTC) > peerStaleAfter) {
			s.facts[peer.Name] = "has a stale heartbeat"
		}
	}
}

func addReadyBeads(s *wakeSnapshot, beads []readyBead, forDispatch bool) {
	for _, bead := range beads {
		if forDispatch && bead.Priority > maxDispatchPriority {
			continue
		}
		s.facts[bead.ID] = fmt.Sprintf("is ready at P%d", bead.Priority)
		// Session names carry the bead id with tmux-unsafe characters dashed.
		if forDispatch && !s.workers["worker-"+strings.NewReplacer(".", "-", ":", "-", " ", "-").Replace(bead.ID)] {
			s.backlog++
		}
	}
}

// addWorkers records workers waiting on someone. The Orchestrator also follows
// a worker's whole life; the Overseer only treats blocked ones as incidents.
func addWorkers(s *wakeSnapshot, workers []healthEntry, wholeLife bool) {
	for _, entry := range workers {
		if !strings.HasPrefix(entry.Name, "worker-") {
			continue
		}
		if wholeLife && entry.Status == "active" {
			s.workers[entry.Name] = true
		}
		if condition := workerCondition(entry, wholeLife); condition != "" {
			s.facts[entry.Name] = condition
		}
	}
}

func workerCondition(entry healthEntry, wholeLife bool) string {
	if entry.Status == "active" && (entry.State == "PERMISSION_PROMPT" || entry.State == "USER_PROMPT") {
		return "is waiting on a prompt"
	}
	if !wholeLife {
		return ""
	}
	if entry.Status != "active" || entry.State == "OFFLINE" {
		return "is offline"
	}
	quiet := parseDuration(entry.TimeSinceLastUpdate)
	switch entry.State {
	case "READY":
		return ""
	case "DONE":
		if quiet >= settledAfter {
			return "finished its turn"
		}
		return ""
	}
	for _, tier := range workerQuietTiers {
		if quiet >= tier {
			return fmt.Sprintf("has shown no activity for %.0fm", tier.Minutes())
		}
	}
	return ""
}
