package ops

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/session"
)

// countingLivenessTmux counts per-session liveness scans, each of which
// costs a tmux and a process-table subprocess with the real backend.
type countingLivenessTmux struct {
	*mockTmux
	calls int
}

func (c *countingLivenessTmux) HarnessLiveness(string) (session.LivenessInfo, error) {
	c.calls++
	return session.LivenessInfo{SessionExists: true, HarnessAlive: true}, nil
}

func doneSupervisors() []*manifest.Manifest {
	var out []*manifest.Manifest
	for _, name := range []string{"a-dispatch", "b-orchestrator", "c-overseer", "d-supervisor"} {
		out = append(out, testManifest(name, manifest.StateDone, time.Now()))
	}
	tagged := testManifest("control-plane", manifest.StateDone, time.Now())
	tagged.Context.Tags = []string{"role:supervisor"}
	return append(out, tagged)
}

func routeOnce(t *testing.T, router *AlertRouter, req AlertRequest) AlertRecord {
	t.Helper()
	if req.Kind == "" {
		req.Kind, req.Source, req.Title, req.Subject = "checker", "c", "t", "s"
	}
	req.Actionability = AlertAgentActionable
	req.OccurredAt = time.Now()
	rec, err := router.Route(context.Background(), req)
	if err != nil {
		t.Fatalf("Route() error = %v", err)
	}
	return rec
}

// Ranking walks every session once per preferred supervisor name and once
// more for role tags. Liveness must be decided once per session before that,
// not re-scanned inside the loops: with the real tmux backend each scan
// spawns subprocesses, all while the queue lock is held.
func TestRoutingChecksEachDoneSessionLivenessOnce(t *testing.T) {
	sessions := doneSupervisors()
	tm := &countingLivenessTmux{mockTmux: newMockTmux()}
	router := NewAlertRouter(&OpContext{Storage: &mockStorage{sessions: sessions}, Tmux: tm})
	router.SetQueuePath(filepath.Join(t.TempDir(), "alerts.jsonl"))
	router.sendMessage = func(context.Context, string, string) error { return nil }

	routeOnce(t, router, AlertRequest{})
	if tm.calls > len(sessions) {
		t.Fatalf("HarnessLiveness called %d times for %d DONE sessions, want at most one scan each", tm.calls, len(sessions))
	}
}

// When the backend can scan many sessions at once, routing must use that:
// one batch scan for the whole active set, no per-session scans.
func TestRoutingPrefersTheBatchLivenessScan(t *testing.T) {
	sessions := doneSupervisors()
	live := map[string]session.LivenessInfo{}
	for _, m := range sessions {
		live[session.TmuxSessionName(m)] = session.LivenessInfo{SessionExists: true, HarnessAlive: true}
	}
	single := &countingLivenessTmux{mockTmux: newMockTmux()}
	tm := &mockTmuxWithBatchLiveness{mockTmuxWithLiveness: &mockTmuxWithLiveness{mockTmux: single.mockTmux, liveness: live}}
	router := NewAlertRouter(&OpContext{Storage: &mockStorage{sessions: sessions}, Tmux: tm})
	router.SetQueuePath(filepath.Join(t.TempDir(), "alerts.jsonl"))
	router.sendMessage = func(context.Context, string, string) error { return nil }

	rec := routeOnce(t, router, AlertRequest{})
	if rec.Status != AlertStatusDispatched {
		t.Fatalf("Status = %q (error %q), want dispatched", rec.Status, rec.Error)
	}
	if tm.batchCalls != 1 {
		t.Fatalf("HarnessLivenessBatch called %d times, want exactly 1", tm.batchCalls)
	}
}

// A DONE target whose tmux session is gone entirely is the definite-absence
// case: the scan answered, and it said there is nothing to deliver to.
func TestRoutingSkipsADoneTargetWhoseTmuxSessionIsGone(t *testing.T) {
	gone := testManifest("gone-relay", manifest.StateDone, time.Now())
	backup := testManifest("vroom-orchestrator", manifest.StateReady, time.Now())
	tm := &mockTmuxWithLiveness{mockTmux: newMockTmux(), liveness: map[string]session.LivenessInfo{
		"gone-relay": {SessionExists: false},
	}}
	router := NewAlertRouter(&OpContext{Storage: &mockStorage{sessions: []*manifest.Manifest{gone, backup}}, Tmux: tm})
	router.SetQueuePath(filepath.Join(t.TempDir(), "alerts.jsonl"))
	var sent []string
	router.sendMessage = func(_ context.Context, recipient, _ string) error {
		sent = append(sent, recipient)
		return nil
	}

	if router.sessionIsReachable("gone-relay") {
		t.Fatal("sessionIsReachable() = true for a DONE session whose tmux session no longer exists")
	}
	rec := routeOnce(t, router, AlertRequest{Target: "gone-relay"})
	if rec.Target != "vroom-orchestrator" || len(sent) != 1 || sent[0] != "vroom-orchestrator-id" {
		t.Fatalf("Target = %q, sent = %v; want the gone target skipped for the live backup", rec.Target, sent)
	}
}

// A failed liveness scan proves nothing either way. For routing the session
// stays a candidate to try (the send performs its own readiness check), so
// a transient probe error does not queue an alert a live supervisor could
// take.
func TestRoutingKeepsAnUnverifiedDoneTargetAsACandidate(t *testing.T) {
	target := testManifest("relay", manifest.StateDone, time.Now())
	tm := &mockTmuxWithLiveness{mockTmux: newMockTmux(), livenessErr: errors.New("ps: resource temporarily unavailable")}
	router := NewAlertRouter(&OpContext{Storage: &mockStorage{sessions: []*manifest.Manifest{target}}, Tmux: tm})
	router.SetQueuePath(filepath.Join(t.TempDir(), "alerts.jsonl"))
	router.sendMessage = func(context.Context, string, string) error { return nil }

	rec := routeOnce(t, router, AlertRequest{Target: "relay"})
	if rec.Status != AlertStatusDispatched || rec.Target != "relay" {
		t.Fatalf("Status/Target = %q/%q (error %q), want an unverified target still tried", rec.Status, rec.Target, rec.Error)
	}
}

// Two sessions sharing the supplied ID prefix make the target ambiguous.
// Resolving to whichever ListSessions returned first would let the same
// configured target silently switch recipients as sessions are updated.
func TestRoutingRejectsAnAmbiguousIDPrefixTarget(t *testing.T) {
	a := testManifest("worker-a", manifest.StateReady, time.Now())
	a.SessionID = "164eb3e7-0000-4000-8000-00000000000a"
	b := testManifest("worker-b", manifest.StateReady, time.Now())
	b.SessionID = "164eb3e7-0000-4000-8000-00000000000b"
	router, sent := testRouterIDOnly(t, a, b)

	if router.sessionIsReachable("164eb3e7") {
		t.Fatal("sessionIsReachable() = true for a prefix shared by two sessions")
	}
	rec := routeOnce(t, router, AlertRequest{Target: "164eb3e7"})
	if len(*sent) != 0 {
		t.Fatalf("sent = %v, want no delivery to an arbitrary match", *sent)
	}
	if rec.Status != AlertStatusQueued || !strings.Contains(rec.Error, "ambiguous") {
		t.Fatalf("Status/Error = %q/%q, want queued with the ambiguity reported", rec.Status, rec.Error)
	}
	// A longer prefix that names one session still resolves.
	if !router.sessionIsReachable("164eb3e7-0000-4000-8000-00000000000a") {
		t.Fatal("sessionIsReachable() = false for an unambiguous full ID")
	}
}

// Names differing only in case are ambiguous under the case-insensitive
// tier, but an exact-case match still wins outright.
func TestRoutingResolvesCaseInsensitiveNamesOnlyWhenUnique(t *testing.T) {
	upper := testManifest("Worker", manifest.StateReady, time.Now())
	lower := testManifest("worker", manifest.StateReady, time.Now())
	router, _ := testRouterIDOnly(t, upper, lower)

	if router.sessionIsReachable("WORKER") {
		t.Fatal("sessionIsReachable(WORKER) = true although two sessions match case-insensitively")
	}
	m, err := router.resolveTargetManifest("worker", []*manifest.Manifest{upper, lower})
	if err != nil || m != lower {
		t.Fatalf("resolveTargetManifest(worker) = %v, %v; want the exact-case match", m, err)
	}
}

// The alert is addressed to the stable session ID routing resolved, so a
// name reclaimed by another session between resolution and send cannot
// redirect it; the record still carries the readable name.
func TestRoutingAddressesTheResolvedSessionByStableID(t *testing.T) {
	router, sent := testRouterIDOnly(t, testManifest("relay", manifest.StateReady, time.Now()))

	rec := routeOnce(t, router, AlertRequest{Target: "relay"})
	if len(*sent) != 1 || (*sent)[0] != "relay-id" {
		t.Fatalf("sent = %v, want delivery addressed to the stable ID relay-id", *sent)
	}
	if rec.Target != "relay" {
		t.Fatalf("Target = %q, want the session name recorded", rec.Target)
	}
}

// A completion alert's source session must never receive it, even when
// delivery to the planned target fails and routing falls back: the source
// just finished work, is DONE, and DONE is reachable, so without the
// exclusion the fallback would relay the completion into its own source
// and wake it to complete again.
func TestRoutingNeverFallsBackIntoAnExcludedSession(t *testing.T) {
	relay := testManifest("relay-target", manifest.StateReady, time.Now())
	source := testManifest("vroom-dispatch", manifest.StateDone, time.Now())
	router, _ := testRouter(t, relay, source)
	var attempts []string
	router.sendMessage = func(_ context.Context, recipient, _ string) error {
		attempts = append(attempts, recipient)
		if recipient == "relay-target-id" {
			return fmt.Errorf("session at a permission prompt")
		}
		return nil
	}

	rec := routeOnce(t, router, AlertRequest{
		Kind: "completion", Source: "agm-completion-watcher", Title: "AGM session idle: vroom-dispatch", Subject: "vroom-dispatch",
		Target: "relay-target", ExcludeSessions: []string{"vroom-dispatch", "vroom-dispatch-id"},
	})
	for _, a := range attempts {
		if a == "vroom-dispatch-id" {
			t.Fatalf("attempts = %v, want the excluded source session never tried", attempts)
		}
	}
	if rec.Status != AlertStatusQueued {
		t.Fatalf("Status = %q, want queued once the only eligible target failed", rec.Status)
	}

	// The exclusion is durable: draining the queued alert later must not
	// deliver it into the source either.
	attempts = nil
	router.sendMessage = func(_ context.Context, recipient, _ string) error {
		attempts = append(attempts, recipient)
		if recipient == "relay-target-id" {
			return fmt.Errorf("still busy")
		}
		return nil
	}
	if _, err := router.DrainQueued(context.Background()); err != nil {
		t.Fatalf("DrainQueued() error = %v", err)
	}
	for _, a := range attempts {
		if a == "vroom-dispatch-id" {
			t.Fatalf("drain attempts = %v, want the excluded source session never tried", attempts)
		}
	}
}
