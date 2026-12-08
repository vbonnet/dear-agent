package ops

import (
	"fmt"
	"strings"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/session"
)

// deliveryCandidate is one recipient routing may try.
type deliveryCandidate struct {
	// recipient is what SendMessage is handed: the session's stable ID
	// whenever one is known.
	recipient string
	// label is the session name recorded on the alert, so the queue and
	// `agm alerts list` stay readable.
	label string
}

// candidateFor builds the candidate for a resolved session.
//
// Delivery is addressed by session ID, not name. Names are reusable: if the
// resolved session were archived or renamed between this snapshot and the
// send, and another session claimed its name, SendMessage would resolve the
// name afresh and deliver the alert to the replacement. SendMessage reloads
// and locks the recipient by stable ID, so handing it the ID keeps delivery
// pinned to the session routing actually chose. A manifest with no ID
// falls back to its name, which is the best identity it has.
func candidateFor(m *manifest.Manifest) deliveryCandidate {
	id := strings.TrimSpace(m.SessionID)
	if id == "" {
		id = m.Name
	}
	return deliveryCandidate{recipient: id, label: m.Name}
}

// sessionExcluded reports whether m is named, by exact name or session ID,
// in exclude. Prefix matching is deliberately not applied: exclusions come
// from a session's own identity, and a prefix could over-exclude an
// unrelated session whose caller-supplied ID shares it.
func sessionExcluded(m *manifest.Manifest, exclude []string) bool {
	if m == nil {
		return false
	}
	for _, e := range exclude {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(m.Name), e) || strings.EqualFold(strings.TrimSpace(m.SessionID), e) {
			return true
		}
	}
	return false
}

// sessionIsReachable reports whether name resolves to exactly one session
// that can receive a delivery right now. It deliberately applies no name
// heuristic: see deliveryCandidates.
//
// It runs its own activeSessions fetch, independent of deliveryCandidates'
// shared one: this method is also a standalone predicate exercised on its
// own (directly, and via tests), so it cannot assume a caller has already
// fetched the list for it.
func (r *AlertRouter) sessionIsReachable(name string) bool {
	sessions, _ := r.activeSessions()
	m, err := r.resolveTargetManifest(name, sessions)
	if err != nil || m == nil {
		return false
	}
	return r.deliverableSessions([]*manifest.Manifest{m})[m]
}

func (r *AlertRouter) tmux() session.TmuxInterface {
	if r.ctx == nil {
		return nil
	}
	return r.ctx.Tmux
}

// deliverableSessions decides, once per session, whether each of sessions
// may be handed a delivery.
//
// DONE sessions are verified against harness liveness (see
// ConfirmSessionLive), through the batch capability when the tmux backend
// has it so N sessions cost a constant number of subprocesses rather than
// a tmux and process-table scan each. This runs once per routed alert,
// under the queue lock, before ranking; ranking then only reads the result.
//
// A session whose verification could not be completed (the scan failed, or
// did not report on it) stays deliverable. That is not treating "unknown"
// as "live": it keeps the session a candidate to *try*, and SendMessage
// performs its own readiness check under the session lock, so a send to a
// session that has actually gone fails and routing moves on to the next
// candidate. Dropping it instead would turn a probe error into "no
// recipient" and queue an alert a live supervisor could have taken.
func (r *AlertRouter) deliverableSessions(sessions []*manifest.Manifest) map[*manifest.Manifest]bool {
	out := make(map[*manifest.Manifest]bool, len(sessions))
	var verify []*manifest.Manifest
	for _, m := range sessions {
		if m == nil {
			continue
		}
		if needsHarnessVerification(m) {
			verify = append(verify, m)
			continue
		}
		out[m] = SessionIsLive(m)
	}
	if len(verify) == 0 {
		return out
	}
	tmux := r.tmux()
	if batcher, ok := tmux.(session.HarnessLivenessBatchChecker); ok {
		names := make([]string, 0, len(verify))
		for _, m := range verify {
			names = append(names, session.TmuxSessionName(m))
		}
		infos, err := batcher.HarnessLivenessBatch(names)
		for _, m := range verify {
			info, found := infos[session.TmuxSessionName(m)]
			out[m] = err != nil || !found || harnessConfirmedLive(info)
		}
		return out
	}
	for _, m := range verify {
		live, err := ConfirmSessionLive(m, tmux)
		out[m] = live || err != nil
	}
	return out
}

// minTargetIDPrefix is the shortest session-ID prefix a target may name.
// Matching too eagerly would route an alert to an unrelated session.
const minTargetIDPrefix = 8

// ambiguousTargetError reports a delivery target that names more than one
// session.
type ambiguousTargetError struct {
	target  string
	matches []string
}

func (e *ambiguousTargetError) Error() string {
	return fmt.Sprintf("relay target %q is ambiguous: matches %s", e.target, strings.Join(e.matches, ", "))
}

// resolveTargetManifest finds the session a delivery target names, across
// every identifier AGM accepts for one: the session's name, its full
// session ID, or a UUID prefix of that ID (see
// ops.SendMessageRequest.Recipient).
//
// Storage.GetSession keys on session ID alone (`WHERE id = ?`), so
// resolving a name through it never matched a row. Every explicitly
// configured relay target was therefore judged unreachable and silently
// dropped, even though `agm completion relay-target set` takes a session
// name and the command's own help documents naming one. Routing then fell
// through to discovery and recorded "no live supervisor session
// discovered" while the configured recipient sat idle and reachable.
//
// Each tier must match exactly one session. A target matching several (two
// sessions sharing an ID prefix, or names differing only in case) is
// reported as ambiguous rather than resolved to whichever the list happened
// to order first: ListSessions orders by recent update, so the same target
// would otherwise silently switch recipients as sessions ran.
//
// sessions is the caller's already-fetched active session list (see
// activeSessions); nil means listing failed or was never attempted, and
// only the GetSession ID fast path below can still resolve target. A nil
// manifest with a nil error means target names no session.
func (r *AlertRouter) resolveTargetManifest(target string, sessions []*manifest.Manifest) (*manifest.Manifest, error) {
	target = strings.TrimSpace(target)
	if r.ctx == nil || r.ctx.Storage == nil || target == "" {
		return nil, nil
	}
	// An ID lookup is the cheap path and stays authoritative when the
	// target really is an ID.
	if m, err := r.ctx.Storage.GetSession(target); err == nil && m != nil {
		return m, nil
	}
	// Name before ID prefix: a session name is what the relay-target
	// surfaces accept, and an exact name must never lose to another
	// session's ID prefix. An exact-case name is preferred over a
	// case-insensitive one for the same reason.
	tiers := []func(*manifest.Manifest) bool{
		func(m *manifest.Manifest) bool { return strings.TrimSpace(m.Name) == target },
		func(m *manifest.Manifest) bool { return strings.EqualFold(strings.TrimSpace(m.Name), target) },
		func(m *manifest.Manifest) bool { return matchesSessionID(m, target) },
	}
	for _, matches := range tiers {
		var found []*manifest.Manifest
		for _, m := range sessions {
			if m != nil && matches(m) {
				found = append(found, m)
			}
		}
		switch len(found) {
		case 0:
			continue
		case 1:
			return found[0], nil
		default:
			names := make([]string, 0, len(found))
			for _, m := range found {
				names = append(names, m.Name)
			}
			return nil, &ambiguousTargetError{target: target, matches: names}
		}
	}
	return nil, nil
}

// matchesSessionID reports whether target is m's session ID or a
// sufficiently long prefix of it.
func matchesSessionID(m *manifest.Manifest, target string) bool {
	id := strings.TrimSpace(m.SessionID)
	if id == "" {
		return false
	}
	if strings.EqualFold(id, target) {
		return true
	}
	return len(target) >= minTargetIDPrefix &&
		len(target) < len(id) &&
		strings.EqualFold(id[:len(target)], target)
}

// needsHarnessVerification reports whether m's recorded state has to be
// confirmed against harness-process liveness before it can be trusted.
//
// DONE is not one signal but two, conflated in the manifest State field.
// The completion watcher only ever stamps it after confirming the composer
// is idle and input-ready (see CompletionWatcher.harnessIdle). But AGM's
// state detector (session.ResolveSessionState, session.DetectState) also
// stamps DONE as its "safe default" whenever hook state is stale or terminal
// parsing is inconclusive, with no such confirmation: the pane may still
// exist while the harness process has exited, or the tmux session may be
// gone entirely. Every other live manifest state already implies a
// confirmed-running harness upstream of the write, so only DONE needs the
// check. API sessions have no pane to check.
func needsHarnessVerification(m *manifest.Manifest) bool {
	return SessionIsLive(m) &&
		strings.ToUpper(strings.TrimSpace(m.State)) == manifest.StateDone &&
		!isAPISessionManifest(m)
}

// harnessConfirmedLive reports whether a liveness scan proves a running
// harness. A session the scan did not find at all is gone, exactly as much
// as a pane with no harness process left in it.
func harnessConfirmedLive(info session.LivenessInfo) bool {
	return info.SessionExists && info.HarnessAlive
}

// ConfirmSessionLive reports whether m can currently receive input,
// additionally verifying actual harness-process liveness for DONE (see
// needsHarnessVerification).
//
// The answer has three outcomes, and they are kept apart:
//   - (true, nil): live, by recorded state or confirmed by the scan.
//   - (false, nil): gone, by recorded state, or the scan found no tmux
//     session or no harness process in it.
//   - (false, err): the scan itself failed, so liveness is undetermined.
//     The caller decides what an unverified session means for it; it must
//     not read it as either live or gone.
//
// tmux may be nil, or an implementation that does not provide the
// HarnessLivenessChecker capability (lightweight mocks, or any
// TmuxInterface predating it): verification is then unavailable and the
// manifest state is trusted, which is how every routing surface behaved
// before the capability existed.
func ConfirmSessionLive(m *manifest.Manifest, tmux session.TmuxInterface) (bool, error) {
	if !needsHarnessVerification(m) {
		return SessionIsLive(m), nil
	}
	checker, ok := tmux.(session.HarnessLivenessChecker)
	if !ok {
		return true, nil
	}
	info, err := checker.HarnessLiveness(session.TmuxSessionName(m))
	if err != nil {
		return false, fmt.Errorf("verify harness liveness of %s: %w", m.Name, err)
	}
	return harnessConfirmedLive(info), nil
}
