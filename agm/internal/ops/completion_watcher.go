package ops

import (
	"context"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/session"
)

// CompletionEvent reports that a session finished a unit of work: its harness
// went idle after being busy, or its tmux session ended.
type CompletionEvent struct {
	SessionID   string `json:"session_id"`
	SessionName string `json:"session_name"`
	Harness     string `json:"harness"`
	// TransitionType is "idle" (harness composer became input-ready after
	// being busy) or "exited" (the tmux session is gone).
	TransitionType string    `json:"transition_type"`
	Output         string    `json:"output,omitempty"`
	DetectedAt     time.Time `json:"detected_at"`
	// Result is the typed result the worker submitted for this completion, nil
	// when it submitted none.
	Result *manifest.WorkerResult `json:"result,omitempty"`
}

// CompletionWatcher observes sessions from the supervisor side — tmux ground
// truth, no reliance on in-session hooks — so it works identically for every
// harness and every create surface (CLI, MCP, supervisor). Work is detected
// as pane-content change; completion as content stability with an input-ready
// composer. When a session completes, the watcher durably persists the result
// tail onto the session record (FinalOutput) and stamps State, then reports
// the event for notification. This is the capture half of the completion →
// capture → surface pipeline (ce-0zng9).
type CompletionWatcher struct {
	ctx *OpContext
	// IdleConfirmTicks is how many consecutive stable, input-ready
	// observations are required after activity before a completion is
	// reported (debounce; default 2).
	IdleConfirmTicks int
	// CaptureLines is how many trailing pane lines are captured (default 200).
	CaptureLines int
	// MaxCaptureBytes caps the persisted final output (default 16 KiB).
	MaxCaptureBytes int
	// DryRun observes and reports events without mutating durable session
	// records (no State or FinalOutput writes). Used by watch-stalled
	// --dry-run so a diagnostic run leaves no trace.
	DryRun bool
	// ReadinessBlindConfirmMultiplier extends the idle debounce for harnesses
	// whose composer stays input-ready while the model is generating
	// (codex-cli's own test fixture documents this), so readiness cannot
	// distinguish idle from a quiet generation or tool interval. A longer
	// stability window sharply reduces — it cannot fully eliminate —
	// premature completions for those harnesses; a definitive per-harness
	// idle signal is tracked as follow-up. Default 3.
	ReadinessBlindConfirmMultiplier int

	observations map[string]*sessionObservation
}

// terminalState reports whether a persisted session state means "finished a
// unit of work" — the states this watcher itself writes on completion.
func terminalState(state string) bool {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case manifest.StateDone, manifest.StateOffline:
		return true
	}
	return false
}

func readinessBlindHarness(harness string) bool {
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case "codex-cli", "codex":
		return true
	}
	return false
}

// completionWrite is the durable half of one detected completion: the state to
// stamp, the tail captured with it, and the instant the transition was
// observed. Retries replay this exact record instead of rebuilding it. A retry
// that restamped time.Now() would report an old tail as captured at recovery
// time, so a consumer ordering on FinalOutputAt would rank stale evidence as
// the freshest — the detection time is a property of the completion, not of the
// attempt that finally managed to write it.
type completionWrite struct {
	state      string
	output     string
	detectedAt time.Time
	result     *manifest.WorkerResult
	before     reportedCompletion // the session's completion before this one
	after      reportedCompletion // what this one leaves for the next
}

// reportedCompletion is what the last completion that went out left behind. The
// record may not say, because that completion's write can fail, or stand down
// for a newer state, and never be repeated.
type reportedCompletion struct {
	output string
	result *manifest.WorkerResult // the session's result, stamped as that completion left it
}

// claim takes the submitted result that belongs to this completion, if any. A
// pane that still shows the last captured output has finished nothing new.
func (w *completionWrite) claim(m *manifest.Manifest) {
	newWork := w.output != m.FinalOutput
	if w.before.result != nil {
		m.WorkerResult = manifest.NewerWorkerResult(m.WorkerResult, w.before.result.Clone())
		newWork = newWork && w.output != w.before.output
	}
	w.result = m.ClaimWorkerResult(w.detectedAt, newWork).Clone()
	w.after = reportedCompletion{output: w.output, result: m.WorkerResult.Clone()}
}

type sessionObservation struct {
	// activitySeen is set when the pane content changed between ticks —
	// harness-agnostic proof the session did work since the last completion.
	// Input readiness alone cannot detect activity: some harnesses (codex-cli)
	// keep the composer input-ready while the model is generating.
	activitySeen bool
	stableTicks  int
	reportedIdle bool
	everExisted  bool
	reportedGone bool
	// exitPersisted tracks whether the OFFLINE/final-output write for a
	// reported exit actually landed. It is separate from reportedGone so a
	// failed write can be retried on later scans without re-notifying the
	// operator about the same exit on every tick.
	exitPersisted bool
	// exitWrite is the record retried until exitPersisted, preserving the
	// original detection time and tail across attempts.
	exitWrite completionWrite
	// idlePersisted tracks whether the DONE/final-output write for a reported
	// idle completion actually landed. Separate from reportedIdle so a failed
	// write is retried on later stable scans without re-emitting the event to
	// the operator; without it a durable session stayed WORKING with no final
	// capture until new pane activity or a watcher restart.
	idlePersisted bool
	// idleWrite is the record retried until idlePersisted, same contract.
	idleWrite completionWrite
	// reported is held against the next completion, so that it cannot take a
	// result that already went out with this one.
	reported  reportedCompletion
	lastTail  string
	baselined bool
}

// NewCompletionWatcher creates a watcher with default thresholds.
func NewCompletionWatcher(ctx *OpContext) *CompletionWatcher {
	return &CompletionWatcher{
		ctx:                             ctx,
		IdleConfirmTicks:                2,
		CaptureLines:                    200,
		MaxCaptureBytes:                 16 * 1024,
		ReadinessBlindConfirmMultiplier: 3,
		observations:                    map[string]*sessionObservation{},
	}
}

// Scan observes every non-archived session once and returns completions that
// crossed the detection threshold since the previous scan. Callers run it on
// an interval; the watcher keeps per-session observation state in memory.
func (cw *CompletionWatcher) Scan(ctx context.Context) ([]CompletionEvent, error) {
	filter := &dolt.SessionFilter{ExcludeArchived: true, Limit: 1000}
	sessions, err := cw.ctx.Storage.ListSessions(filter)
	if err != nil {
		return nil, ErrStorageError("completion_watcher.list_sessions", err)
	}

	var events []CompletionEvent
	seen := make(map[string]bool, len(sessions))
	for _, m := range sessions {
		seen[m.SessionID] = true
		if event := cw.observe(ctx, m); event != nil {
			events = append(events, *event)
		}
	}
	// Drop observation state for records that left the active set (archived or
	// deleted) so memory does not grow without bound.
	for id := range cw.observations {
		if !seen[id] {
			delete(cw.observations, id)
		}
	}
	return events, nil
}

func (cw *CompletionWatcher) observe(ctx context.Context, m *manifest.Manifest) *CompletionEvent {
	// Pure API sessions have no pane by design (see SendMessage's provider
	// transaction path). Every signal this watcher reads is tmux ground truth,
	// so an absent target says nothing about them — without this guard an API
	// session left in WORKING would take the restart exception in observeGone
	// and be reported as a false "exited" completion, then persisted OFFLINE.
	if isAPISessionManifest(m) {
		return nil
	}

	obs := cw.observations[m.SessionID]
	if obs == nil {
		obs = &sessionObservation{}
		cw.observations[m.SessionID] = obs
	}

	// The canonical helper applies the same sanitization the session was
	// actually created with. Targeting the raw display name instead would probe
	// a different pane for any manifest whose name needed sanitizing (e.g.
	// "my.session" is created as "mysession" but normalizes to "my-session"
	// here), reporting a live WORKING session as exited and persisting OFFLINE.
	tmuxName := session.TmuxSessionName(m)

	exists, err := cw.sessionExists(ctx, tmuxName)
	if err != nil {
		return nil // a tmux backend failure proves nothing about the session
	}

	if !exists {
		return cw.observeGone(obs, m)
	}
	obs.everExisted = true
	obs.reportedGone = false
	obs.exitPersisted = false

	// A failed or blank capture is not evidence of stable content. Without
	// this, repeated capture failures on a live pane would keep falling through
	// to the readiness probe and advance the stability window, eventually
	// firing a completion that persists DONE and surfaces a stale lastTail
	// without a single observation of stable pane contents.
	tail, captured := cw.capturePaneTail(tmuxName)
	if !captured {
		obs.stableTicks = 0
		return nil
	}
	if cw.observeActivity(obs, m, tail) {
		return nil
	}
	if obs.reportedIdle {
		// The completion was already reported. If its durable write failed,
		// quietly retry it here rather than re-emitting the event, so the
		// session does not stay WORKING with no final capture. The retry
		// replays the original record — same tail, same detection time — and
		// persistCompletion stands down if a newer state transition landed in
		// the meantime.
		if !obs.idlePersisted {
			obs.idlePersisted = cw.settle(obs, m.SessionID, &obs.idleWrite)
		}
		return nil
	}
	if !obs.activitySeen {
		return nil
	}
	// Content is stable. Completion additionally requires the composer to be
	// input-ready so a session parked on a permission prompt or overlay is
	// left to the stall detector rather than reported as done.
	if !cw.harnessIdle(ctx, tmuxName, m.Harness) {
		return nil
	}
	obs.stableTicks++
	if obs.stableTicks < cw.requiredStableTicks(m.Harness) {
		return nil
	}

	obs.reportedIdle = true
	obs.activitySeen = false
	obs.stableTicks = 0
	detectedAt := time.Now()
	event := &CompletionEvent{
		SessionID:      m.SessionID,
		SessionName:    m.Name,
		Harness:        m.Harness,
		TransitionType: "idle",
		Output:         obs.lastTail,
		DetectedAt:     detectedAt,
	}
	obs.idleWrite = completionWrite{state: manifest.StateDone, output: obs.lastTail, detectedAt: detectedAt, before: obs.reported}
	obs.idleWrite.claim(m)
	obs.idlePersisted = cw.settle(obs, m.SessionID, &obs.idleWrite)
	event.Result = obs.idleWrite.result
	return event
}

// observeActivity folds one captured pane tail into the observation state and
// reports whether the session showed fresh activity this tick (in which case
// the caller stops: an active session cannot be completing).
//
// First observation establishes the content baseline. A restart (launchd
// bounce, host reboot) must not swallow a completion that happened while the
// watcher was down: the durable session state — persisted by this same
// pipeline — says whether the session was mid-work when last seen, so a
// persisted WORKING state counts as observed activity and the normal
// stability + readiness path can emit the missed completion. Sessions with no
// such evidence stay baseline-only, so pre-watcher history is never replayed.
//
// On a change after a completion, the durable record must stop claiming
// DONE/OFFLINE while the session works. The in-memory flag alone is not
// enough — after a watcher restart the observation is fresh (reportedIdle
// false) while the record still carries the terminal state written before the
// restart, which would leave an actively working session looking finished to
// every durable-state consumer (filterMergeCandidates and friends) until it
// completes again. Rearm from the persisted state too.
func (cw *CompletionWatcher) observeActivity(obs *sessionObservation, m *manifest.Manifest, tail string) bool {
	changed := obs.lastTail != tail
	obs.lastTail = tail
	if !obs.baselined {
		obs.baselined = true
		if strings.EqualFold(strings.TrimSpace(m.State), manifest.StateWorking) {
			obs.activitySeen = true
		}
		return false
	}
	if !changed {
		return false
	}
	if obs.reportedIdle || terminalState(m.State) {
		cw.persistState(m.SessionID, manifest.StateWorking)
	}
	obs.activitySeen = true
	obs.stableTicks = 0
	obs.reportedIdle = false
	return true
}

// observeGone handles a session whose tmux target is confirmed absent. Only
// sessions the watcher saw alive report an exit — with one restart exception:
// a session never seen alive whose durable state still says WORKING was
// mid-work when last persisted, so its disappearance during a watcher restart
// is a completion the operator must hear about. Everything else with a
// pre-watcher tmux is history and is not replayed.
func (cw *CompletionWatcher) observeGone(obs *sessionObservation, m *manifest.Manifest) *CompletionEvent {
	if obs.reportedGone {
		// The operator has already heard about this exit, but the durable write
		// may have failed. Retry it quietly until it lands: without this, a
		// transient storage failure leaves the record in WORKING forever with no
		// final output, even after storage recovers.
		if !obs.exitPersisted {
			obs.exitPersisted = cw.settle(obs, m.SessionID, &obs.exitWrite)
		}
		return nil
	}
	if !obs.everExisted && !strings.EqualFold(strings.TrimSpace(m.State), manifest.StateWorking) {
		return nil
	}
	obs.reportedGone = true
	detectedAt := time.Now()
	obs.exitWrite = completionWrite{state: manifest.StateOffline, output: obs.lastTail, detectedAt: detectedAt, before: obs.reported}
	obs.exitWrite.claim(m)
	obs.exitPersisted = cw.settle(obs, m.SessionID, &obs.exitWrite)
	event := &CompletionEvent{
		SessionID:      m.SessionID,
		SessionName:    m.Name,
		Harness:        m.Harness,
		TransitionType: "exited",
		Output:         obs.lastTail,
		DetectedAt:     detectedAt,
		Result:         obs.exitWrite.result,
	}
	return event
}

// requiredStableTicks is the idle debounce for one harness: the configured
// baseline, extended for readiness-blind harnesses whose composer cannot
// signal busy.
func (cw *CompletionWatcher) requiredStableTicks(harness string) int {
	required := cw.IdleConfirmTicks
	if readinessBlindHarness(harness) && cw.ReadinessBlindConfirmMultiplier > 1 {
		required *= cw.ReadinessBlindConfirmMultiplier
	}
	return required
}

// sessionExists resolves tmux ground truth for exit detection. It prefers the
// strict capability, which distinguishes an absent exact target from socket,
// permission, and timeout failures — the plain HasSession collapses every
// tmux exec failure into "absent", which would turn a transient tmux outage
// into a wave of false "exited" completions and OFFLINE records. When only
// the plain checker exists (test fakes), its answer is used as-is.
func (cw *CompletionWatcher) sessionExists(ctx context.Context, tmuxName string) (bool, error) {
	if strict, ok := cw.ctx.Tmux.(session.StrictSessionExistenceChecker); ok {
		return strict.HasSessionStrict(ctx, tmuxName)
	}
	return cw.ctx.Tmux.HasSession(tmuxName)
}

// harnessIdle reports whether the harness composer is input-ready. A session
// that cannot be classified is treated as busy — a failed probe proves nothing
// and must not fire a completion.
func (cw *CompletionWatcher) harnessIdle(ctx context.Context, tmuxName, harness string) bool {
	checker, ok := cw.ctx.Tmux.(session.InputReadinessChecker)
	if !ok {
		return false
	}
	readiness, err := checker.CheckInputReadiness(ctx, tmuxName, harness)
	if err != nil {
		return false
	}
	return readiness.Ready
}

func (cw *CompletionWatcher) capturePaneTail(tmuxName string) (string, bool) {
	capturer, ok := cw.ctx.Tmux.(session.PaneOutputCapturer)
	if !ok {
		return "", false
	}
	tail, err := capturer.CapturePaneTail(tmuxName, cw.CaptureLines)
	if err != nil || strings.TrimSpace(tail) == "" {
		return "", false
	}
	if len(tail) > cw.MaxCaptureBytes {
		tail = tail[len(tail)-cw.MaxCaptureBytes:]
		// A byte slice can start mid-rune; drop the partial rune so the
		// persisted capture stays valid UTF-8.
		for i := 0; i < len(tail) && i < utf8.UTFMax; i++ {
			if utf8.RuneStart(tail[i]) {
				tail = tail[i:]
				break
			}
		}
	}
	return tail, true
}

// settle writes a completion down and keeps what the next one has to know about
// it, whether or not the write lands.
func (cw *CompletionWatcher) settle(obs *sessionObservation, sessionID string, write *completionWrite) bool {
	settled := cw.persistCompletion(sessionID, write)
	obs.reported = write.after
	return settled
}

// persistCompletion durably records the completion on the session record so
// the result survives pane teardown and is readable by every metadata surface.
// It re-reads the current record and patches only the completion fields — the
// manifest observed at scan start may be stale, and rewriting it wholesale
// could clobber concurrent updates (tags, notes, harness switches) made since.
// Best-effort: a storage failure must not stop the watch loop and the event is
// still reported for notification (the notification itself carries the output,
// so the operator never loses the result), but the failure is logged loudly
// rather than discarded.
//
// The write is stamped with the completion's own detection time rather than
// the attempt's, so a retry after a storage outage does not present an old tail
// as freshly captured. It returns true when the completion is settled — either
// written, or superseded by a newer state transition — and false only while the
// write is still owed, which is what drives the retry on later scans.
func (cw *CompletionWatcher) persistCompletion(sessionID string, write *completionWrite) bool {
	if cw.DryRun {
		return true
	}
	current, err := cw.ctx.Storage.GetSession(sessionID)
	if err != nil || current == nil {
		slog.Warn("completion-watcher: could not load session for durable completion write; notification still carries the output",
			"session_id", sessionID, "error", err)
		return false
	}
	// A newer state transition wins. Between a failed write and its retry the
	// session can accept new work and a state hook can persist WORKING; the
	// pane tail has not changed yet, so this retry still looks due. Replaying
	// the completion there stamps DONE over an actively running task, which
	// every durable-state consumer then reads as finished until fresh output
	// happens to rearm the watcher. The completion is superseded rather than
	// pending, so the retry stops instead of fighting the newer writer.
	if current.StateUpdatedAt.After(write.detectedAt) {
		slog.Info("completion-watcher: durable completion superseded by a newer state transition; not retrying",
			"session_id", sessionID, "completion_state", write.state,
			"completion_detected_at", write.detectedAt, "current_state", current.State,
			"current_state_source", current.StateSource, "current_state_updated_at", current.StateUpdatedAt)
		return true
	}
	current.State = write.state
	current.StateUpdatedAt = write.detectedAt
	current.StateSource = "completion-watcher"
	write.claim(current)
	if write.output != "" {
		current.FinalOutput = write.output
		current.FinalOutputAt = write.detectedAt
	}
	if err := cw.ctx.Storage.UpdateSession(current); err != nil {
		slog.Warn("completion-watcher: durable completion write failed; notification still carries the output",
			"session_id", sessionID, "state", write.state, "error", err)
		return false
	}
	return true
}

// persistState updates only the durable state fields (no output capture),
// used when a completed session takes new work. Best-effort under the same
// contract as persistCompletion.
func (cw *CompletionWatcher) persistState(sessionID string, state string) {
	if cw.DryRun {
		return
	}
	current, err := cw.ctx.Storage.GetSession(sessionID)
	if err != nil || current == nil {
		slog.Warn("completion-watcher: could not load session for state update", "session_id", sessionID, "error", err)
		return
	}
	current.State = state
	current.StateUpdatedAt = time.Now()
	current.StateSource = "completion-watcher"
	if err := cw.ctx.Storage.UpdateSession(current); err != nil {
		slog.Warn("completion-watcher: state update failed", "session_id", sessionID, "state", state, "error", err)
	}
}
