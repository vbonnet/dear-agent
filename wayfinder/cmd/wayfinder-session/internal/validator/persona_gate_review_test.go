package validator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/pkg/reviewpersona"
)

// planPersonas are the PLAN gate's required personas, all of which can block.
var planPersonas = []string{"tech-lead", "security-engineer", "qa-engineer"}

const threeApproachPlan = `# PLAN Design

## Approach A: Microservices

Split the service by domain so each team deploys alone.

**Pros:**
- Independent deploys

**Cons:**
- Operational complexity

**Complexity:** high, with a long timeline and rollout risks.

## Approach B: Modular monolith

Keep one deployable with strict module boundaries enforced in CI.

**Pros:**
- Simple operations

**Cons:**
- Shared release train

**Complexity:** medium, with a short timeline and few risks.

## Approach C: Serverless functions

Move each endpoint to a managed function behind the gateway.

**Pros:**
- No servers to run

**Cons:**
- Cold starts and vendor lock-in

**Complexity:** medium, with a medium timeline and cost risks.
`

func writePlan(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "PLAN-design.md"), []byte(threeApproachPlan), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// voteAs returns a reviewer whose personas vote as given, with the persona's
// real power to block from the registry.
func voteAs(verdicts map[string]string) personaReviewer {
	return func(_ context.Context, persona, _, _, phase string) (*Vote, error) {
		v, ok := verdicts[persona]
		if !ok {
			return nil, fmt.Errorf("no verdict scripted for %s", persona)
		}
		vote := &Vote{Persona: persona, Phase: phase, Verdict: v, CanBlock: reviewpersona.CanBlock(persona)}
		if v == "NO-GO" {
			vote.Blockers = []string{persona + " found a blocker"}
		}
		return vote, nil
	}
}

func allGO() map[string]string {
	return map[string]string{"tech-lead": "GO", "security-engineer": "GO", "qa-engineer": "GO", "product-manager": "GO"}
}

func api() []reviewpersona.Backend { return []reviewpersona.Backend{reviewpersona.BackendAPI} }

func TestPlanGatePassesWhenEveryBlockingPersonaVotesGO(t *testing.T) {
	withReview(t, api(), nil, voteAs(allGO()))
	l := &GateLedger{}
	if err := ValidateGate(writePlan(t), "PLAN", nil, l); err != nil {
		t.Fatalf("ValidateGate: %v", err)
	}
	if got := l.Stamp(); got != "review=passed" {
		t.Errorf("Stamp() = %q, want review=passed", got)
	}
}

// TestPlanGateDoesNotBlockWithoutCredentials pins the owner's rule: a missing
// key (or a CLI that is not signed in) skips the review and records it.
func TestPlanGateDoesNotBlockWithoutCredentials(t *testing.T) {
	cases := map[string]func(t *testing.T){
		"nothing configured": func(t *testing.T) { withReview(t, nil, nil, voteAs(allGO())) },
		"every backend refused its credentials": func(t *testing.T) {
			withReview(t, api(), nil, func(context.Context, string, string, string, string) (*Vote, error) {
				return nil, fmt.Errorf("%w (oauth: not logged in)", reviewpersona.ErrNoCredentials)
			})
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			setup(t)
			l := &GateLedger{}
			if err := ValidateGate(writePlan(t), "PLAN", nil, l); err != nil {
				t.Fatalf("PLAN blocked without credentials: %v", err)
			}
			entries := l.Entries()
			if len(entries) != 1 || entries[0].Result != ResultSkipped {
				t.Fatalf("want one skipped review, got %v", entries)
			}
		})
	}
}

// TestPlanGateBlocksWhenTheReviewBreaks pins the other half: a review that
// was set up to run and never produced a vote holds PLAN.
func TestPlanGateBlocksWhenTheReviewBreaks(t *testing.T) {
	withReview(t, api(), nil, func(_ context.Context, persona, _, _, _ string) (*Vote, error) {
		if persona == "security-engineer" {
			return nil, errors.New("review answer holds no JSON object")
		}
		return voteAs(allGO())(context.Background(), persona, "", "", "PLAN")
	})
	err := ValidateGate(writePlan(t), "PLAN", nil, &GateLedger{})
	if err == nil || !strings.Contains(err.Error(), "CONDITIONAL") {
		t.Fatalf("want a CONDITIONAL block, got %v", err)
	}
	if !strings.Contains(err.Error(), "security-engineer review failed") {
		t.Errorf("block does not say which review broke: %v", err)
	}
}

func TestMisconfiguredBackendBlocksPlanButOnlyWarnsOnAdvisoryGates(t *testing.T) {
	withReview(t, nil, errors.New("DEAR_AGENT_REVIEW_BACKEND names unknown backend \"gpt\""), voteAs(allGO()))
	if err := ValidateGate(writePlan(t), "PLAN", nil, &GateLedger{}); err == nil {
		t.Fatal("PLAN passed with a misconfigured review backend")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SPEC-solution-requirements.md"), []byte("# SPEC\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := &GateLedger{}
	if err := ValidateGate(dir, "SPEC", nil, l); err != nil {
		t.Fatalf("advisory gate blocked: %v", err)
	}
	if e := l.Entries(); len(e) != 1 || e[0].Result != ResultNotPassed {
		t.Fatalf("want review=not-passed, got %v", e)
	}
}

func TestOnlyPersonasThatCanBlockHoldABlockingGate(t *testing.T) {
	if reviewpersona.CanBlock("product-manager") {
		t.Fatal("test assumes product-manager cannot block")
	}
	gate := NewMultiPersonaGate(t.TempDir(), nil)
	config := &GateConfig{Tier: GateTierBlocking, RequiredPersonas: append([]string{"product-manager"}, planPersonas...)}

	goVotes := []Vote{
		{Persona: "tech-lead", Verdict: "GO", CanBlock: true},
		{Persona: "security-engineer", Verdict: "GO", CanBlock: true},
		{Persona: "qa-engineer", Verdict: "GO", CanBlock: true},
	}
	if r := gate.aggregateVotes(append(goVotes, Vote{Persona: "product-manager", Verdict: "NO-GO"}), nil, config); r.Status != "PASSED" {
		t.Errorf("NO-GO from a persona that cannot block gave %s, want PASSED", r.Status)
	}
	if r := gate.aggregateVotes(goVotes, nil, config); r.Status != "PASSED" {
		t.Errorf("missing vote from a persona that cannot block gave %s, want PASSED", r.Status)
	}
	noGo := []Vote{goVotes[0], goVotes[1], {Persona: "qa-engineer", Verdict: "NO-GO", CanBlock: true}}
	if r := gate.aggregateVotes(noGo, []string{"qa"}, config); r.Status != "BLOCKED" {
		t.Errorf("NO-GO from a persona that can block gave %s, want BLOCKED", r.Status)
	}
	onlyAdvisers := &GateConfig{Tier: GateTierBlocking, RequiredPersonas: []string{"product-manager"}}
	if r := gate.aggregateVotes([]Vote{{Persona: "product-manager", Verdict: "GO"}}, nil, onlyAdvisers); r.Status != "CONDITIONAL" {
		t.Errorf("blocking gate with no persona able to block gave %s, want CONDITIONAL", r.Status)
	}
}

// TestGatePersonasAreInTheRegistry keeps the gate table and the shared
// registry in step: an unknown persona would fail every review.
func TestGatePersonasAreInTheRegistry(t *testing.T) {
	gate := NewMultiPersonaGate(t.TempDir(), nil)
	for _, phase := range []string{"SPEC", "PLAN", "SETUP", "BUILD"} {
		for _, id := range gate.getGateConfig(phase).RequiredPersonas {
			if _, err := reviewpersona.Lookup(id); err != nil {
				t.Errorf("%s gate: %v", phase, err)
			}
		}
	}
	for _, id := range planPersonas {
		if !reviewpersona.CanBlock(id) {
			t.Errorf("PLAN persona %s cannot block", id)
		}
	}
}

func TestReviewWithMapsTheRegistryAndBackendIntoTheVote(t *testing.T) {
	runner := reviewpersona.Runner{
		Backends: api(),
		CallAPI: func(context.Context, string, string, string) (string, error) {
			return `{"summary":"one blocker","findings":[{"severity":"HIGH","message":"no rollback"}]}`, nil
		},
	}
	vote, err := reviewWith(runner)(context.Background(), "qa-engineer", "PLAN-design.md", threeApproachPlan, "PLAN")
	if err != nil {
		t.Fatal(err)
	}
	if vote.Verdict != "NO-GO" || !vote.CanBlock || vote.Backend != "api" {
		t.Errorf("vote = %+v, want a blocking NO-GO from the api backend", vote)
	}
	if _, err := reviewWith(runner)(context.Background(), "ml-wizard", "PLAN-design.md", "x", "PLAN"); err == nil {
		t.Error("a persona missing from the registry was reviewed")
	}
}

// scripted returns a reviewer that answers each persona from the map and
// reports refused credentials for every persona not in it.
func scripted(answers map[string]func() (*Vote, error)) personaReviewer {
	return func(_ context.Context, persona, _, _, _ string) (*Vote, error) {
		if answer, ok := answers[persona]; ok {
			return answer()
		}
		return nil, fmt.Errorf("%w (oauth: not logged in)", reviewpersona.ErrNoCredentials)
	}
}

func goVote(persona string) func() (*Vote, error) {
	return func() (*Vote, error) { return voteAs(allGO())(context.Background(), persona, "", "", "PLAN") }
}

// TestPlanGateKeepsEarlierVerdictsWhenCredentialsRunOut is the regression for
// a NO-GO, or a broken review, being dropped because a later persona could
// not sign in. A missing login may skip a review that found nothing; it must
// not erase what an earlier one found.
func TestPlanGateKeepsEarlierVerdictsWhenCredentialsRunOut(t *testing.T) {
	cases := map[string]struct {
		answers   map[string]func() (*Vote, error)
		wantBlock string
	}{
		"blocking NO-GO before the login ran out": {
			answers: map[string]func() (*Vote, error){
				"tech-lead": goVote("tech-lead"),
				"security-engineer": func() (*Vote, error) {
					return voteAs(map[string]string{"security-engineer": "NO-GO"})(context.Background(), "security-engineer", "", "", "PLAN")
				},
			},
			wantBlock: "BLOCKED",
		},
		"broken review before the login ran out": {
			answers: map[string]func() (*Vote, error){
				"tech-lead": func() (*Vote, error) { return nil, errors.New("review answer is empty") },
			},
			wantBlock: "CONDITIONAL",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			withReview(t, api(), nil, scripted(tc.answers))
			l := &GateLedger{}
			err := ValidateGate(writePlan(t), "PLAN", nil, l)
			if err == nil || !strings.Contains(err.Error(), tc.wantBlock) {
				t.Fatalf("want a %s block, got %v (ledger %v)", tc.wantBlock, err, l.Entries())
			}
			if !strings.Contains(err.Error(), "could not run") {
				t.Errorf("block does not say a later review could not run: %v", err)
			}
			// Every persona left unreviewed is named (WFVALID-39).
			if !strings.Contains(err.Error(), "qa-engineer") {
				t.Errorf("block does not name the trailing unrun persona: %v", err)
			}
		})
	}

	// Only approvals before the login ran out: no block, but not a skip or a
	// pass either. The ledger says the review is incomplete (WFVALID-41).
	withReview(t, api(), nil, scripted(map[string]func() (*Vote, error){"tech-lead": goVote("tech-lead")}))
	l := &GateLedger{}
	if err := ValidateGate(writePlan(t), "PLAN", nil, l); err != nil {
		t.Fatalf("PLAN blocked when only an approval came before the login ran out: %v", err)
	}
	e := l.Entries()
	if len(e) != 1 || e[0].Result != ResultNotPassed || !strings.Contains(e[0].Reason, "incomplete: 1 of 3") {
		t.Fatalf("want one incomplete review, got %v", e)
	}

	// No vote at all before the login ran out is still a recorded skip.
	withReview(t, api(), nil, scripted(nil))
	l = &GateLedger{}
	if err := ValidateGate(writePlan(t), "PLAN", nil, l); err != nil {
		t.Fatalf("PLAN blocked on a missing login: %v", err)
	}
	if e := l.Entries(); len(e) != 1 || e[0].Result != ResultSkipped {
		t.Fatalf("want one skipped review, got %v", e)
	}
}

// TestConfiguredBackendThatRefusesBlocksPlan: a backend the user named that
// turns its credentials down is a configured reviewer failing (WFVALID-40).
func TestConfiguredBackendThatRefusesBlocksPlan(t *testing.T) {
	withReview(t, api(), nil, func(context.Context, string, string, string, string) (*Vote, error) {
		return nil, fmt.Errorf("%w (api: 401)", reviewpersona.ErrConfiguredBackendRefused)
	})
	err := ValidateGate(writePlan(t), "PLAN", nil, &GateLedger{})
	if err == nil || !strings.Contains(err.Error(), "review failed") {
		t.Fatalf("want PLAN blocked by a configured backend refusing, got %v", err)
	}
}

// TestQuorumCountsDistinctPersonas: two GO votes from one persona do not
// stand in for a second required persona (WFVALID-42).
func TestQuorumCountsDistinctPersonas(t *testing.T) {
	g := &MultiPersonaGate{}
	config := &GateConfig{Tier: GateTierBlocking, RequiredPersonas: []string{"tech-lead", "security-engineer"}}
	dup := []Vote{
		{Persona: "tech-lead", Verdict: "GO", CanBlock: true},
		{Persona: "tech-lead", Verdict: "GO", CanBlock: true},
	}
	if r := g.aggregateVotes(dup, nil, config); r.Status == "PASSED" {
		t.Errorf("two GO votes from one persona passed a two-persona quorum: %+v", r)
	}
	both := []Vote{
		{Persona: "tech-lead", Verdict: "GO", CanBlock: true},
		{Persona: "security-engineer", Verdict: "GO", CanBlock: true},
	}
	if r := g.aggregateVotes(both, nil, config); r.Status != "PASSED" {
		t.Errorf("both personas approving gave %+v", r)
	}
}

// TestAdvisoryGateWithAMissingPersonaIsNotAPass (WFVALID-41).
func TestAdvisoryGateWithAMissingPersonaIsNotAPass(t *testing.T) {
	g := &MultiPersonaGate{}
	config := &GateConfig{Tier: GateTierAdvisory, RequiredPersonas: []string{"tech-lead", "product-manager"}}
	votes := []Vote{{Persona: "tech-lead", Verdict: "GO", CanBlock: true}}
	if r := g.aggregateVotes(votes, nil, config); r.Status == "PASSED" {
		t.Errorf("advisory review missing a persona passed: %+v", r)
	}
}

// TestGateDeadlineHoldsAcrossPersonas: the caller's cancellation reaches
// every persona review, and a cancelled gate never passes (WFVALID-43).
func TestGateDeadlineHoldsAcrossPersonas(t *testing.T) {
	// A caller that is already done gets no review at all, and the gate
	// does not pass (WFVALID-43). The running-review and mid-loop cases are
	// TestCancellingTheGateStopsARunningCLIReview and
	// TestCancelledGateStopsTheLoopAndNamesTheRest.
	var calls int
	withReview(t, api(), nil, func(ctx context.Context, persona, _, _, _ string) (*Vote, error) {
		calls++
		return voteAs(allGO())(ctx, persona, "", "", "PLAN")
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := ValidateGateContext(ctx, writePlan(t), "PLAN", nil, &GateLedger{})
	if err == nil {
		t.Fatal("a cancelled PLAN review passed")
	}
	if calls != 0 {
		t.Errorf("%d reviews ran for a caller that was already cancelled", calls)
	}
}

func TestBoundedCLIUsesWhatIsLeftOfTheDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	time.Sleep(time.Millisecond)
	if _, err := boundedCLI(ctx, []string{"-p"}, nil, "prompt"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("boundedCLI after the deadline gave %v", err)
	}
}

// TestCancellingTheGateStopsARunningCLIReview runs a real child in place of
// the Claude Code CLI. Once it has started, the caller cancels: the gate
// returns promptly, blocks, and starts no review for the next persona
// (WFVALID-43).
func TestCancellingTheGateStopsARunningCLIReview(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("needs sh")
	}
	bin := t.TempDir()
	starts := filepath.Join(bin, "starts")
	// The child prints a "not signed in" result before it is killed, so a
	// cancel that lost to the exit error would read as a missing login and
	// skip PLAN (REVIEWPERSONA-16).
	script := "#!/bin/sh\necho '{\"type\":\"result\",\"is_error\":true,\"result\":\"Invalid API key · Please run /login\"}'\necho started >> \"" + starts + "\"\nexec sleep 30\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	runner := reviewpersona.Runner{Backends: []reviewpersona.Backend{reviewpersona.BackendOAuth}, RunCLI: boundedCLI}
	withReview(t, []reviewpersona.Backend{reviewpersona.BackendOAuth}, nil, reviewWith(runner))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(starts); err == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	begin := time.Now()
	err := ValidateGateContext(ctx, writePlan(t), "PLAN", nil, &GateLedger{})
	if took := time.Since(begin); took > 15*time.Second {
		t.Fatalf("gate took %s after the caller cancelled", took)
	}
	if err == nil {
		t.Fatal("a cancelled PLAN review passed")
	}
	data, readErr := os.ReadFile(starts)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if n := strings.Count(string(data), "started"); n != 1 {
		t.Errorf("the CLI started %d times; no review should follow a cancellation", n)
	}
}

func writeOneApproachPlan(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	plan := "# PLAN Design\n\n## Approach A: Monolith\n\nOne approach only.\n\n## Decision\n\nMonolith.\n"
	if err := os.WriteFile(filepath.Join(dir, "PLAN-design.md"), []byte(plan), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestMissingLoginSkipsBeforeLateralThinking: a claude CLI on PATH that is
// not signed in resolves as a backend. PLAN must still reach the missing-login
// skip, not block on lateral thinking first (WFVALID-35). Once a login works,
// lateral thinking is enforced as before.
func TestMissingLoginSkipsBeforeLateralThinking(t *testing.T) {
	oauth := []reviewpersona.Backend{reviewpersona.BackendOAuth}
	withReview(t, oauth, nil, scripted(nil))
	l := &GateLedger{}
	if err := ValidateGate(writeOneApproachPlan(t), "PLAN", nil, l); err != nil {
		t.Fatalf("PLAN blocked on lateral thinking before the missing login skipped it: %v", err)
	}
	if e := l.Entries(); len(e) != 1 || e[0].Result != ResultSkipped {
		t.Fatalf("want one skipped review, got %v", e)
	}

	withReview(t, oauth, nil, voteAs(allGO()))
	if err := ValidateGate(writeOneApproachPlan(t), "PLAN", nil, &GateLedger{}); err == nil {
		t.Fatal("a one-approach PLAN passed with a working login")
	}
}

// TestIncompleteReviewKeepsAnAdvisoryNoGo runs the real reviewer, persona
// registry and answer parser on fixed API replies. On SPEC, product-manager
// (which cannot block) reports a high finding and the login then runs out
// before tech-lead: the gate stays incomplete and keeps product-manager's
// concern, without blocking. The same replies on PLAN come from tech-lead,
// which can block, so PLAN blocks (WFVALID-41). The finding's severity
// is lowercase on purpose: case does not weaken it.
func TestIncompleteReviewKeepsAnAdvisoryNoGo(t *testing.T) {
	const concern = `{"summary":"one concern","findings":[{"severity":"high","message":"success criteria cannot be measured"}]}`
	install := func() {
		calls := 0
		runner := reviewpersona.Runner{
			Backends: api(),
			CallAPI: func(context.Context, string, string, string) (string, error) {
				calls++
				if calls == 1 {
					return concern, nil
				}
				return "", fmt.Errorf("%w: 401", reviewpersona.ErrCredentials)
			},
		}
		withReview(t, api(), nil, reviewWith(runner))
	}

	install()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SPEC-solution-requirements.md"), []byte("# SPEC\n\nWhen X, the system shall Y.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := &GateLedger{}
	if err := ValidateGate(dir, "SPEC", nil, l); err != nil {
		t.Fatalf("an advisory NO-GO blocked SPEC: %v", err)
	}
	e := l.Entries()
	if len(e) != 1 || e[0].Result != ResultNotPassed || !strings.Contains(e[0].Reason, "incomplete") ||
		!strings.Contains(e[0].Reason, "advisory NO-GO from product-manager") {
		t.Fatalf("ledger lost the advisory NO-GO: %v", e)
	}

	install()
	err := ValidateGate(writePlan(t), "PLAN", nil, &GateLedger{})
	if err == nil {
		t.Fatal("PLAN passed although tech-lead, which can block, reported a high finding")
	}
	if !strings.Contains(err.Error(), "security-engineer, qa-engineer review could not run") {
		t.Errorf("PLAN block does not name the personas the missing login stopped: %v", err)
	}
}

// TestAdvisoryGateWithNoVotesWarns: an advisory gate whose personas all
// failed reports CAUTION, not the blocking gate's CONDITIONAL (WFVALID-41),
// while a blocking gate with no votes keeps CONDITIONAL.
func TestAdvisoryGateWithNoVotesWarns(t *testing.T) {
	g := &MultiPersonaGate{}
	failed := []string{"tech-lead review failed: boom", "product-manager review failed: boom"}
	advisory := &GateConfig{Tier: GateTierAdvisory, RequiredPersonas: []string{"tech-lead", "product-manager"}}
	if r := g.aggregateVotes(nil, failed, advisory); r.Status != "CAUTION" || len(r.Blockers) != len(failed) {
		t.Errorf("advisory gate with no votes gave %+v", r)
	}
	blocking := &GateConfig{Tier: GateTierBlocking, RequiredPersonas: []string{"tech-lead", "security-engineer"}}
	if r := g.aggregateVotes(nil, failed, blocking); r.Status != "CONDITIONAL" {
		t.Errorf("blocking gate with no votes gave %+v", r)
	}
}

// TestCancelledGateStopsTheLoopAndNamesTheRest: once the caller cancels,
// no further persona is asked, and the block names every unrun persona
// together (WFVALID-39, 43).
func TestCancelledGateStopsTheLoopAndNamesTheRest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var asked []string
	withReview(t, api(), nil, func(c context.Context, persona, _, _, _ string) (*Vote, error) {
		asked = append(asked, persona)
		cancel()
		return voteAs(allGO())(c, persona, "", "", "PLAN")
	})
	err := ValidateGateContext(ctx, writePlan(t), "PLAN", nil, &GateLedger{})
	if err == nil {
		t.Fatal("a cancelled PLAN review passed")
	}
	if len(asked) != 1 {
		t.Errorf("personas asked after the cancel: %v", asked)
	}
	if !strings.Contains(err.Error(), "security-engineer, qa-engineer review could not run") {
		t.Errorf("block does not name the unrun personas together: %v", err)
	}
}
