package ops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/config"
	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

// AlertSeverity is how urgent an alert is, as classified from its text.
type AlertSeverity string

// Severity levels, ordered most to least urgent.
const (
	AlertSeverityCritical AlertSeverity = "critical"
	AlertSeverityWarning  AlertSeverity = "warning"
	AlertSeverityInfo     AlertSeverity = "info"
)

// AlertActionability is who can actually act on an alert, and so decides
// whether it is routed to an agent, paged to a human, or recorded quietly.
type AlertActionability string

// Actionability classes. AlertAgentActionable is the default routing path.
const (
	AlertAgentActionable AlertActionability = "agent_actionable"
	AlertHumanOnly       AlertActionability = "human_only"
	AlertInformational   AlertActionability = "informational"
)

// AlertStatus is the outcome of routing one alert.
type AlertStatus string

// Routing outcomes. Queued means delivery failed or had no target and the
// record is retained for a later attempt.
const (
	AlertStatusQueued     AlertStatus = "queued"
	AlertStatusDispatched AlertStatus = "dispatched"
	AlertStatusPagedHuman AlertStatus = "paged_human"
	AlertStatusQuiet      AlertStatus = "quiet"
	AlertStatusSuppressed AlertStatus = "suppressed"
)

const (
	// alertQueueTailBytes bounds how much of the queue file a dedupe read
	// touches. Every routed alert performs this read, so scanning the whole
	// file would make alert handling slower the longer a watcher has run.
	alertQueueTailBytes int64 = 1 << 20

	// alertQueueMaxBytes is the size at which the queue rotates. The file
	// receives every dispatched, quiet, suppressed, and queued record, so
	// without rotation it grows without bound on a long-running host.
	alertQueueMaxBytes int64 = 8 << 20

	// alertLockTimeout bounds how long routing waits for the queue lock.
	// On timeout routing proceeds unserialized: a duplicate page is a far
	// better failure than an alert dropped because a peer process was slow.
	alertLockTimeout = 5 * time.Second
)

// AlertRequest is an inbound alert before classification and routing.
type AlertRequest struct {
	Kind          string
	Source        string
	Title         string
	Body          string
	Subject       string
	Severity      AlertSeverity
	Actionability AlertActionability
	Target        string
	OccurredAt    time.Time
	// DedupeKey distinguishes two alerts that are otherwise identical.
	// Callers that can recur legitimately within the dedupe window must set
	// it: a persistent worker finishing two tasks produces the same kind,
	// source, subject, and title both times, and without an occurrence
	// identity the second result would be discarded as a duplicate.
	DedupeKey string
	// ExcludeSessions names sessions (by exact name or session ID) that
	// must never receive this alert, whichever candidate routing reaches.
	// A completion alert sets it to the session it reports on: filtering
	// only the first resolved target would still let a fallback candidate
	// relay the completion back into its own source, waking it to complete
	// again.
	ExcludeSessions []string
	Meta            map[string]any
}

// AlertRecord is the durable record of one routed alert, appended to the
// queue file so later routing can dedupe against it.
type AlertRecord struct {
	ID            string             `json:"id"`
	Fingerprint   string             `json:"fingerprint"`
	Workspace     string             `json:"workspace,omitempty"`
	Kind          string             `json:"kind"`
	Source        string             `json:"source"`
	Title         string             `json:"title"`
	Body          string             `json:"body"`
	Subject       string             `json:"subject,omitempty"`
	Severity      AlertSeverity      `json:"severity"`
	Actionability AlertActionability `json:"actionability"`
	Status        AlertStatus        `json:"status"`
	// PriorStatus is the status of the record a suppressed alert duplicates,
	// so a caller can tell "already delivered" from "already failed".
	PriorStatus AlertStatus `json:"prior_status,omitempty"`
	Target      string      `json:"target,omitempty"`
	OccurredAt  time.Time   `json:"occurred_at"`
	RecordedAt  time.Time   `json:"recorded_at"`
	RepeatCount int         `json:"repeat_count,omitempty"`
	Error       string      `json:"error,omitempty"`
	// ExcludeSessions is carried from the request so a later DrainQueued
	// retry honors the same exclusions as the original delivery attempt.
	ExcludeSessions []string       `json:"exclude_sessions,omitempty"`
	Meta            map[string]any `json:"meta,omitempty"`
}

// Delivered reports whether this routing outcome actually reached someone.
//
// Suppression counts only when the record it duplicates was itself
// delivered. Treating every suppressed result as success would let a
// repeat of an alert that was merely queued report delivery, so a caller
// such as stall recovery would publish "recovered" while nobody had ever
// seen the original page.
func (rec AlertRecord) Delivered() bool {
	switch rec.Status {
	case AlertStatusDispatched, AlertStatusPagedHuman:
		return true
	case AlertStatusSuppressed:
		return rec.PriorStatus == AlertStatusDispatched || rec.PriorStatus == AlertStatusPagedHuman
	case AlertStatusQuiet:
		// Informational alerts have no recipient by design; recording one
		// is the whole delivery.
		return true
	case AlertStatusQueued:
		// Queued is the router's word for "delivery failed"; the record is
		// retained so a later drain can try again.
		return false
	default:
		return false
	}
}

// AlertRouter classifies alerts and delivers them to a live agent session or
// a human recipient, recording every outcome to the queue file.
type AlertRouter struct {
	ctx            *OpContext
	queuePath      string
	dedupeWindow   time.Duration
	humanRecipient string
	workspace      string
	now            func() time.Time
	lockTimeout    time.Duration
	// sendMessage delivers one alert to one recipient. Nil uses the real
	// SendMessage; in-package tests replace it so routing decisions can be
	// exercised without a live tmux session.
	sendMessage func(ctx context.Context, recipient, message string) error
}

// NewAlertRouter builds a router with default queue path and dedupe window.
func NewAlertRouter(ctx *OpContext) *AlertRouter {
	return &AlertRouter{
		ctx:            ctx,
		queuePath:      DefaultAlertQueuePath(),
		dedupeWindow:   30 * time.Minute,
		humanRecipient: strings.TrimSpace(os.Getenv("AGM_HUMAN_ALERT_RECIPIENT")),
		workspace:      workspaceIdentity(ctx),
		now:            time.Now,
		lockTimeout:    alertLockTimeout,
	}
}

// workspaceIdentity names the workspace an alert came from.
//
// The default queue lives under the user's home directory and is shared by
// every workspace on the host, so without this, two workspaces running
// watchers with the same session and checker names would suppress each
// other's alerts, and the record would not say which one produced it.
//
// Most callers build an OpContext without a Config (see
// newOpContextWithStorage), so relying on that alone would leave every
// alert unscoped and the fix inert. Falling back to config.DetectWorkspace
// resolves the same workspace the session store itself resolved, which is
// the identity that actually distinguishes two concurrent meshes.
func workspaceIdentity(ctx *OpContext) string {
	if ctx != nil && ctx.Config != nil {
		if ws := strings.TrimSpace(ctx.Config.Storage.Workspace); ws != "" {
			return ws
		}
		if ws := strings.TrimSpace(ctx.Config.Workspace); ws != "" {
			return ws
		}
	}
	// A host with no detectable workspace gets an empty scope, which is the
	// pre-existing single-scope behavior rather than a failure.
	ws, err := config.DetectWorkspace("")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(ws)
}

// DefaultAlertQueuePath returns the default alert queue file path.
func DefaultAlertQueuePath() string {
	if path := strings.TrimSpace(os.Getenv("AGM_ALERT_QUEUE")); path != "" {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "agm-alerts.jsonl")
	}
	return filepath.Join(home, ".agm", "alerts", "queue.jsonl")
}

// SetQueuePath overrides where routed alerts are recorded.
func (r *AlertRouter) SetQueuePath(path string) {
	r.queuePath = path
}

// SetDedupeWindow overrides how long an identical alert is suppressed.
func (r *AlertRouter) SetDedupeWindow(window time.Duration) {
	r.dedupeWindow = window
}

// SetWorkspace overrides the workspace recorded on and deduped by alerts.
func (r *AlertRouter) SetWorkspace(workspace string) {
	r.workspace = strings.TrimSpace(workspace)
}

// Route classifies req, delivers it to the appropriate target, and appends
// the outcome to the queue. A delivery failure is recorded on the returned
// record rather than returned as an error, so the alert is never lost.
//
// The dedupe read, the delivery, and the append are one critical section
// held under an inter-process lock. They have to be: the queue file is
// shared by every watcher on the host (a launchd one and a hand-started
// one, say), so if each could complete its dedupe read before either
// appended, both would dispatch the page the window exists to collapse.
func (r *AlertRouter) Route(ctx context.Context, req AlertRequest) (AlertRecord, error) {
	req = classifyAlert(req)
	if req.OccurredAt.IsZero() {
		req.OccurredAt = r.now()
	}
	fp := r.fingerprint(req)

	release := r.lockQueue()
	defer release()

	if prev, ok := r.recentDelivered(fp, req.OccurredAt); ok {
		rec := r.record(req, fp)
		rec.ID = prev.ID
		rec.Status = AlertStatusSuppressed
		rec.PriorStatus = prev.Status
		rec.Target = prev.Target
		rec.RepeatCount = prev.RepeatCount + 1
		rec.Error = fmt.Sprintf("suppressed duplicate of %s", prev.RecordedAt.Format(time.RFC3339))
		// Persist the suppression: otherwise repeats are invisible to
		// `agm alerts list` and RepeatCount can never grow past one.
		if err := r.appendLocked(rec); err != nil {
			return rec, err
		}
		return rec, nil
	}

	rec := r.deliver(ctx, req, fp)
	if err := r.appendLocked(rec); err != nil {
		return rec, err
	}
	return rec, nil
}

// deliver performs the routing decision for one classified request.
func (r *AlertRouter) deliver(ctx context.Context, req AlertRequest, fp string) AlertRecord {
	rec := r.record(req, fp)
	switch req.Actionability {
	case AlertInformational:
		rec.Status = AlertStatusQuiet
	case AlertHumanOnly:
		rec.Status = AlertStatusPagedHuman
		if r.humanRecipient == "" {
			rec.Status = AlertStatusQueued
			rec.Error = "human-only alert has no AGM_HUMAN_ALERT_RECIPIENT"
		} else if err := r.send(ctx, r.humanRecipient, humanAlertMessage(rec)); err != nil {
			rec.Status = AlertStatusQueued
			rec.Error = err.Error()
		} else {
			rec.Target = r.humanRecipient
		}
	case AlertAgentActionable:
		fallthrough
	default:
		// Unclassified actionability routes as agent-actionable: an alert
		// nobody classified is better delivered to an agent than dropped.
		r.dispatchToAgent(ctx, &rec, req.Target)
	}
	return rec
}

// dispatchToAgent tries every live candidate in preference order before
// giving up.
//
// Stopping at the first candidate would queue a critical alert whenever the
// preferred session merely cannot accept input right now (sitting at a
// permission prompt, say) even though another live supervisor was ready to
// take it.
func (r *AlertRouter) dispatchToAgent(ctx context.Context, rec *AlertRecord, explicit string) {
	candidates, lookupErr := r.deliveryCandidates(explicit, rec.ExcludeSessions)
	if len(candidates) == 0 {
		rec.Status = AlertStatusQueued
		if lookupErr != nil {
			// Surface the lookup failure rather than reporting the
			// misleading "no live supervisor session discovered": nothing
			// was actually ruled out here, the session list or the target
			// could not be resolved at all.
			rec.Error = "no candidates: " + lookupErr.Error()
		} else {
			rec.Error = "no live supervisor session discovered"
		}
		return
	}
	var failures []string
	for _, c := range candidates {
		err := r.send(ctx, c.recipient, agentAlertMessage(*rec))
		if err == nil {
			rec.Status = AlertStatusDispatched
			rec.Target = c.label
			return
		}
		failures = append(failures, fmt.Sprintf("%s: %v", c.label, err))
	}
	rec.Status = AlertStatusQueued
	rec.Target = candidates[0].label
	rec.Error = "all candidates failed: " + strings.Join(failures, "; ")
}

// ResolveTarget reports the recipient an agent-actionable alert would be
// delivered to right now, or "" if none is reachable.
//
// Callers that must filter an event against its own routing destination
// use this to take one snapshot, then pass that snapshot back as the
// request Target. Filtering against a separately discovered target and
// then letting Route rediscover its own would reopen the window where an
// event is relayed into the very session it reports.
func (r *AlertRouter) ResolveTarget(explicit string) string {
	candidates, _ := r.deliveryCandidates(explicit, nil)
	if len(candidates) == 0 {
		return ""
	}
	return candidates[0].label
}

// deliveryCandidates lists recipients to try, in order.
//
// An explicitly configured target is checked for liveness only. The
// supervisor-name heuristic belongs to discovery: applying it to an
// explicit target would discard a perfectly good pinned recipient whose
// name happens not to contain a supervisor keyword, which is exactly what
// pinning is for.
//
// The active session list is fetched once and shared by both the explicit
// lookup and supervisor discovery, which otherwise each ran the identical
// ListSessions query back to back on every routed alert.
//
// Sessions named in exclude are never candidates, whether reached as the
// explicit target or through discovery (see AlertRequest.ExcludeSessions).
//
// The returned error reports a ListSessions failure or an ambiguous
// explicit target, if any, so a caller that ends up with no candidates can
// tell "genuinely nothing is live" from "the lookup could not be completed"
// instead of reporting the former for both.
func (r *AlertRouter) deliveryCandidates(explicit string, exclude []string) ([]deliveryCandidate, error) {
	sessions, listErr := r.activeSessions()
	if listErr != nil {
		listErr = fmt.Errorf("session list unavailable: %w", listErr)
	}
	deliverable := r.deliverableSessions(sessions)

	var candidates []deliveryCandidate
	var targetErr error
	if target := strings.TrimSpace(explicit); target != "" {
		var c *deliveryCandidate
		c, targetErr = r.explicitCandidate(target, sessions, deliverable, listErr, exclude)
		if c != nil {
			candidates = append(candidates, *c)
		}
	}
	var live []*manifest.Manifest
	for _, m := range sessions {
		if m != nil && deliverable[m] && !sessionExcluded(m, exclude) {
			live = append(live, m)
		}
	}
	for _, m := range rankSupervisors(live) {
		c := candidateFor(m)
		if !slices.ContainsFunc(candidates, func(have deliveryCandidate) bool { return have.recipient == c.recipient }) {
			candidates = append(candidates, c)
		}
	}
	return candidates, errors.Join(listErr, targetErr)
}

// explicitCandidate turns an explicitly configured target into a delivery
// candidate, or nil when it names no deliverable, non-excluded session. The
// error reports an ambiguous target.
func (r *AlertRouter) explicitCandidate(target string, sessions []*manifest.Manifest, deliverable map[*manifest.Manifest]bool, listErr error, exclude []string) (*deliveryCandidate, error) {
	m, err := r.resolveTargetManifest(target, sessions)
	switch {
	case err != nil:
		// Ambiguous: delivering to whichever match came first would let
		// one configured target silently switch recipients.
		return nil, err
	case m != nil:
		ok, known := deliverable[m]
		if !known {
			// Resolved through the GetSession fast path, which can return
			// a manifest outside the listed set.
			ok = r.deliverableSessions([]*manifest.Manifest{m})[m]
		}
		if !ok || sessionExcluded(m, exclude) {
			return nil, nil
		}
		// Deliver through the identity resolveTargetManifest actually
		// matched, not the raw target string: see candidateFor.
		c := candidateFor(m)
		return &c, nil
	case listErr != nil:
		// The name/ID-prefix search never got to run against real data
		// because listing failed; that is an inconclusive lookup, not
		// proof the target is gone. Treating it as absent here would turn
		// a transient storage error into a confident routing decision that
		// silently drops a real recipient. Keep the operator's pinned
		// target as a candidate and let the send itself succeed or fail.
		if slices.ContainsFunc(exclude, func(e string) bool { return strings.EqualFold(strings.TrimSpace(e), target) }) {
			return nil, nil
		}
		return &deliveryCandidate{recipient: target, label: target}, nil
	}
	return nil, nil
}

// activeSessions lists the workspace's non-archived sessions once, for
// callers that need to search or rank the live set.
//
// The query is unbounded on purpose: a page limit here would let a
// workspace with more live sessions than that limit silently exclude an
// older-but-live session from ever being found by name — only the
// GetSession ID fast path in resolveTargetManifest would still reach it. A
// nil, nil result (no error, no rows) means the router has no storage
// configured, which is a valid, if inert, configuration rather than a
// failure.
func (r *AlertRouter) activeSessions() ([]*manifest.Manifest, error) {
	if r.ctx == nil || r.ctx.Storage == nil {
		return nil, nil
	}
	return r.ctx.Storage.ListSessions(&dolt.SessionFilter{ExcludeArchived: true})
}

func classifyAlert(req AlertRequest) AlertRequest {
	text := strings.ToLower(req.Kind + " " + req.Title + " " + req.Body + " " + req.Subject)
	// Remember whether the caller stated an actionability. Keyword inference
	// may fill an unstated one, but must never overrule a stated one: a
	// worker result that merely mentions fixing an OAuth credential is still
	// the agent-actionable completion its caller typed, and reclassifying it
	// human-only would queue it unseen on any host without
	// AGM_HUMAN_ALERT_RECIPIENT.
	actionabilityStated := req.Actionability != ""
	if req.Severity == "" {
		req.Severity = AlertSeverityInfo
	}
	if !actionabilityStated {
		req.Actionability = AlertInformational
	}
	if alertContainsAny(text, "auth at risk", "auth-at-risk", "provider quota halted", "quota halted", "flywheel stalled", "disk floor", "spawn failure", "spawn failures") {
		req.Severity = AlertSeverityCritical
		if !actionabilityStated {
			req.Actionability = AlertAgentActionable
		}
	}
	if !actionabilityStated &&
		alertContainsAny(text, "credential", "oauth", "manual decision", "needs valentin", "human approval") &&
		!alertContainsAny(text, "auth at risk", "auth-at-risk") {
		req.Actionability = AlertHumanOnly
		if req.Severity == "" || req.Severity == AlertSeverityInfo {
			req.Severity = AlertSeverityWarning
		}
	}
	if req.Kind == "completion" && req.Actionability == AlertInformational {
		req.Severity = AlertSeverityInfo
	}
	return req
}

func alertContainsAny(s string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(s, needle) {
			return true
		}
	}
	return false
}

func (r *AlertRouter) record(req AlertRequest, fp string) AlertRecord {
	recorded := r.now()
	return AlertRecord{
		ID:            fmt.Sprintf("alert-%d-%s", recorded.Unix(), fp[:12]),
		Fingerprint:   fp,
		Workspace:     r.workspace,
		Kind:          req.Kind,
		Source:        req.Source,
		Title:         req.Title,
		Body:          req.Body,
		Subject:       req.Subject,
		Severity:      req.Severity,
		Actionability: req.Actionability,
		Status:        AlertStatusQueued,
		OccurredAt:    req.OccurredAt,
		RecordedAt:    recorded,
		Meta:          req.Meta,

		ExcludeSessions: req.ExcludeSessions,
	}
}

// fingerprint is the dedupe identity of an alert.
//
// Severity and actionability are part of it so an alert that escalates
// inside the dedupe window is delivered rather than suppressed: a checker
// going from warning to critical is new information, not a repeated page.
// Workspace is part of it so two workspaces sharing the host-wide queue do
// not silence each other. DedupeKey lets a caller declare occurrence
// identity for alerts that legitimately recur.
func (r *AlertRouter) fingerprint(req AlertRequest) string {
	parts := []string{
		r.workspace, req.Kind, req.Source, req.Subject, req.Title,
		string(req.Severity), string(req.Actionability), req.DedupeKey,
	}
	sum := sha256.Sum256([]byte(strings.ToLower(strings.Join(parts, "\x00"))))
	return hex.EncodeToString(sum[:])
}

// recentDelivered finds a recent record with this fingerprint that actually
// reached someone.
//
// A prior record that was only queued must not suppress this attempt: that
// earlier alert never got to anyone, so the repeat is the retry that
// finally delivers it. Suppressing against it would strand the alert
// forever behind its own failed predecessor.
func (r *AlertRouter) recentDelivered(fp string, occurredAt time.Time) (AlertRecord, bool) {
	if r.queuePath == "" || r.dedupeWindow <= 0 {
		return AlertRecord{}, false
	}
	records, err := ReadAlertRecords(r.queuePath, 500)
	if err != nil {
		return AlertRecord{}, false
	}
	for _, rec := range slices.Backward(records) {
		if rec.Fingerprint != fp || rec.Status == AlertStatusSuppressed {
			continue
		}
		if !rec.Delivered() {
			return AlertRecord{}, false
		}
		if occurredAt.Sub(rec.OccurredAt) <= r.dedupeWindow {
			return rec, true
		}
		return AlertRecord{}, false
	}
	return AlertRecord{}, false
}

// DrainQueued re-attempts delivery for alerts recorded as queued and never
// delivered since.
//
// Without this, an auth, quota, disk, or spawn alert raised while no
// supervisor was reachable would sit in the file forever: persistence is
// not delivery, and nothing else reads the queue. Callers run it whenever
// a supervisor may have become available, and it reports how many alerts
// it managed to deliver.
//
// One bound worth stating rather than hiding: the drain considers the most
// recent 500 records, so an alert queued behind more than that many later
// records is not retried here. It is not stranded, because dedupe no
// longer suppresses against a queued record, so the next occurrence of
// that alert delivers it; and `agm alerts list --status queued` still
// shows it.
func (r *AlertRouter) DrainQueued(ctx context.Context) (int, error) {
	release := r.lockQueue()
	defer release()

	records, err := ReadAlertRecords(r.queuePath, 500)
	if err != nil {
		return 0, err
	}
	// Latest status per fingerprint: a fingerprint whose most recent record
	// was delivered needs no drain.
	latest := map[string]AlertRecord{}
	order := []string{}
	for _, rec := range records {
		if _, seen := latest[rec.Fingerprint]; !seen {
			order = append(order, rec.Fingerprint)
		}
		latest[rec.Fingerprint] = rec
	}

	delivered := 0
	for _, fp := range order {
		rec := latest[fp]
		if rec.Status != AlertStatusQueued {
			continue
		}
		if rec.Actionability == AlertHumanOnly && r.humanRecipient == "" {
			// Still no human recipient configured; nothing changed.
			continue
		}
		retry := rec
		retry.RecordedAt = r.now()
		retry.Error = ""
		retry.RepeatCount = rec.RepeatCount + 1
		if rec.Actionability == AlertHumanOnly {
			if err := r.send(ctx, r.humanRecipient, humanAlertMessage(retry)); err != nil {
				continue
			}
			retry.Status = AlertStatusPagedHuman
			retry.Target = r.humanRecipient
		} else {
			r.dispatchToAgent(ctx, &retry, rec.Target)
			if retry.Status != AlertStatusDispatched {
				continue
			}
		}
		if err := r.appendLocked(retry); err != nil {
			return delivered, err
		}
		delivered++
	}
	return delivered, nil
}

// discoverSupervisors lists live supervisor sessions in preference order,
// fetching the active session list itself. deliveryCandidates instead ranks
// the list it already fetched, so a routed alert triggers one ListSessions
// query rather than two; this form remains for callers (including tests)
// exercising discovery on its own.
func (r *AlertRouter) discoverSupervisors() []string {
	sessions, err := r.activeSessions()
	if err != nil {
		return nil
	}
	deliverable := r.deliverableSessions(sessions)
	var live []*manifest.Manifest
	for _, m := range sessions {
		if m != nil && deliverable[m] {
			live = append(live, m)
		}
	}
	var names []string
	for _, m := range rankSupervisors(live) {
		names = append(names, m.Name)
	}
	return names
}

// rankSupervisors orders the supervisor sessions among live, a list the
// caller has already filtered to deliverable sessions, most preferred
// first.
//
// Reachability is decided once per session before this runs (see
// deliverableSessions), not inside these loops: each check of a DONE
// session can cost tmux and process-table scans, and the ranking visits
// every session once per preferred name plus once more for role tags.
//
// A session qualifies by conventional name or by an explicit supervisor
// role tag. Requiring the name alone would queue alerts on a mesh whose
// supervisor is called something like control-plane but is tagged
// role:supervisor, even though it is live and ready.
func rankSupervisors(live []*manifest.Manifest) []*manifest.Manifest {
	var ranked []*manifest.Manifest
	for _, preferred := range supervisorNamePreference {
		for _, m := range live {
			if m == nil || slices.Contains(ranked, m) {
				continue
			}
			if strings.Contains(strings.ToLower(m.Name), preferred) {
				ranked = append(ranked, m)
			}
		}
	}
	// Role-tagged supervisors rank after conventionally named ones, but
	// they are candidates rather than being invisible.
	for _, m := range live {
		if m == nil || slices.Contains(ranked, m) || !sessionHasSupervisorRoleTag(m) {
			continue
		}
		ranked = append(ranked, m)
	}
	return ranked
}

// supervisorNamePreference orders the conventional supervisor names most to
// least preferred.
var supervisorNamePreference = []string{"dispatch", "orchestrator", "overseer", "supervisor", "meta-"}

// supervisorRoleTags are the role tags that mark a session as a supervisor
// regardless of its name.
var supervisorRoleTags = []string{"role:orchestrator", "role:overseer", "role:supervisor", "role:meta-orchestrator"}

// sessionIsTerminal reports whether a session can no longer receive input.
//
// DONE is deliberately not terminal. The completion watcher stamps DONE on
// every session that finishes a unit of work, so treating it as terminal
// made a session disqualify itself as a notification recipient the moment
// it did any work. In steady state that left zero eligible targets: every
// live session had completed something, ResolveTarget rejected the
// operator's explicitly configured relay target, discovery returned
// nothing, and every completion alert queued behind "no live supervisor
// session discovered" while the intended recipient sat idle at its
// composer, plainly able to receive.
//
// DONE means "finished a unit of work", which is the state in which a
// harness is most able to accept input, not least. Only OFFLINE and
// ARCHIVED describe a session that has actually gone away.
func sessionIsTerminal(m *manifest.Manifest) bool {
	if m == nil {
		return true
	}
	state := strings.ToUpper(strings.TrimSpace(m.State))
	if state == manifest.StateOffline || state == "ARCHIVED" {
		return true
	}
	return m.Lifecycle == manifest.LifecycleArchived
}

func sessionHasSupervisorRoleTag(m *manifest.Manifest) bool {
	if m == nil {
		return false
	}
	for _, tag := range m.Context.Tags {
		if alertContainsAny(strings.ToLower(tag), supervisorRoleTags...) {
			return true
		}
	}
	return false
}

// SessionIsLiveSupervisorCandidate reports whether m is a live session that
// routing may treat as a supervisor, by conventional name or role tag.
//
// This is the one owner of that policy. Escalation routing used to carry
// its own copy, and the two had already drifted on how they recognized an
// archived session, so a change to routing eligibility altered alerting and
// escalation differently.
func SessionIsLiveSupervisorCandidate(m *manifest.Manifest) bool {
	if m == nil || sessionIsTerminal(m) {
		return false
	}
	if alertContainsAny(strings.ToLower(m.Name), supervisorNamePreference...) {
		return true
	}
	return sessionHasSupervisorRoleTag(m)
}

// SessionIsLive reports whether a session can still receive input. It is
// the one liveness rule every routing surface shares, so escalation and
// alerting cannot drift on what counts as an archived or finished session.
//
// It trusts the manifest State as recorded. Callers that can verify actual
// harness liveness (any surface holding a session.TmuxInterface) should
// prefer ConfirmSessionLive instead: DONE is ambiguous on its own (see
// that function), and this predicate has no way to disambiguate it.
func SessionIsLive(m *manifest.Manifest) bool {
	return !sessionIsTerminal(m)
}

// SupervisorNamePreference returns the conventional supervisor name order,
// so other routing surfaces rank candidates the same way this one does.
func SupervisorNamePreference() []string {
	return slices.Clone(supervisorNamePreference)
}

func (r *AlertRouter) send(ctx context.Context, recipient, message string) error {
	if r.sendMessage != nil {
		return r.sendMessage(ctx, recipient, message)
	}
	if r.ctx == nil {
		return fmt.Errorf("nil OpContext in AlertRouter")
	}
	relayCtx := *r.ctx
	relayCtx.Context = ctx
	result, err := SendMessage(&relayCtx, &SendMessageRequest{Recipient: recipient, Message: message})
	if err != nil {
		return err
	}
	if !result.Delivered {
		return fmt.Errorf("send to %s not delivered", recipient)
	}
	return nil
}

func agentAlertMessage(rec AlertRecord) string {
	return fmt.Sprintf("[agm-alert] %s/%s: %s\nSubject: %s\n%s\n\nAct autonomously if possible. If blocked by human-only authority or credentials, escalate upward with receipts.",
		rec.Severity, rec.Actionability, rec.Title, rec.Subject, rec.Body)
}

func humanAlertMessage(rec AlertRecord) string {
	return fmt.Sprintf("[agm-human-alert] %s: %s\nSubject: %s\n%s", rec.Severity, rec.Title, rec.Subject, rec.Body)
}
