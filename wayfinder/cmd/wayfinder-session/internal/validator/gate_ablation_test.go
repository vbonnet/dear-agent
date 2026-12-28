package validator

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/history"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// The gate ablation answers one question for each gate: what would get through
// without it? Every labeled project runs once with all gates on. A project that
// a gate rejects runs a second time with only that gate off, which shows
// whether another gate stops it or it gets through. A gate that did not reject
// a project cannot change that project's outcome, so it is not run off there.
//
// Print the table with:
//
//	go test ./wayfinder/cmd/wayfinder-session/internal/validator -run TestGateAblation -v
//
// Add -artifacts -outputdir <dir> to keep one JSON record per run.

// switchableGates is every gate an ablation run may leave out.
var switchableGates = []string{
	gateDeliverableExists, gateDeliverableSize, gateFrontmatter, gateMethodologyHash,
	gateQuestions, gatePhaseBoundary, gateResearchContent, gateResearchDecision,
	gateResearchRoute, gateResearchRecheck, gateDesignDocs, gateSpecEARS, gateSpecFreeze,
	gatePlanDoc, gateApproaches, gateBuildEvidence, gateRollbackPlan, gateGitCommitted,
	gateChildren, GateFailFirst, GateBuild, GateTests, GateCodeVerification,
}

// ablationRun is the record of one run. GateOff is empty for a full run.
type ablationRun struct {
	Case       string                   `json:"case"`
	Label      defectKind               `json:"label"`
	GateOff    string                   `json:"gate_off,omitempty"`
	RejectedBy string                   `json:"rejected_by,omitempty"`
	Reason     string                   `json:"reason,omitempty"`
	Verified   string                   `json:"verified"`
	Took       map[string]time.Duration `json:"took_ns"`

	err error
}

// ablationProject is a Git repository holding a Wayfinder project directory
// next to other source code. The first failed step sticks in err, so a change
// can be written as a plain list of steps and run outside the test goroutine.
type ablationProject struct {
	dir string
	git *gittest.Sandbox
	err error
}

func (p *ablationProject) try(err error) {
	if p.err == nil {
		p.err = err
	}
}

func (p *ablationProject) write(name, content string) {
	path := filepath.Join(p.dir, name)
	p.try(os.MkdirAll(filepath.Dir(path), 0o700))
	p.try(os.WriteFile(path, []byte(content), 0o600))
}

func (p *ablationProject) remove(names ...string) {
	for _, name := range names {
		p.try(os.Remove(filepath.Join(p.dir, name)))
	}
}

func (p *ablationProject) replace(name, from, to string) {
	data, err := os.ReadFile(filepath.Join(p.dir, name))
	p.try(err)
	if !strings.Contains(string(data), from) {
		p.try(fmt.Errorf("%s does not contain %q", name, from))
		return
	}
	p.write(name, strings.Replace(string(data), from, to, 1))
}

func (p *ablationProject) runGit(args ...string) {
	if out, err := p.git.Output(p.dir, args...); err != nil {
		p.try(fmt.Errorf("git %s: %w: %s", args[0], err, out))
	}
}

func (p *ablationProject) commit(message string) {
	p.runGit("add", "-A", ":/")
	p.runGit("commit", "-q", "-m", message)
}

// writeAgainstMethod writes a method file and a problem statement that declares
// the hash of exactly that version.
func (p *ablationProject) writeAgainstMethod(method string) {
	p.write(methodFile, method)
	sum, err := calculatePhaseEngramHash(filepath.Join(p.dir, methodFile))
	p.try(err)
	p.write(problemFile, deliverableWithEngram("PROBLEM", methodFile, sum, goodProblem))
}

// child adds a child project in the given state that holds no deliverables. A
// completed one claims every phase in its history.
func (p *ablationProject) child(state string) {
	st := status.NewStatusV2("child", status.ProjectTypeFeature, status.RiskLevelM)
	st.Status = state
	if state == status.StatusV2Completed {
		for _, phase := range status.AllPhases() {
			st.UpdatePhase(phase, status.PhaseStatusCompleted, status.OutcomeSuccess)
			st.SetCurrentWaypoint(phase)
		}
		st.CompletionDate = &st.UpdatedAt
	}
	dir := filepath.Join(p.dir, status.TasksDirectoryName, "child")
	p.try(os.MkdirAll(dir, 0o700))
	p.try(status.WriteV2ToDir(st, dir))
	p.commit("add child")
}

// newAblationProject builds a sound project that has reached the case's phase,
// then applies the case's change.
func newAblationProject(git *gittest.Sandbox, root string, c ablationCase) (*ablationProject, *status.StatusV2) {
	p := &ablationProject{git: git, dir: filepath.Join(root, "wf", "retry-budget")}
	at := slices.Index(status.AllPhases(), c.phase)
	reached := func(phase string) bool {
		i := slices.Index(status.AllPhases(), phase)
		return i < at || (i == at && !c.start)
	}

	researchBody, err := ablationResearchBody()
	p.try(err)

	p.try(os.MkdirAll(p.dir, 0o700))
	p.write("../service/dispatch.go", "package service\n")
	for _, f := range []struct{ phase, name, content string }{
		{"CHARTER", charterFile, deliverable("CHARTER", "# Charter\n\nStop unlimited launch retries. Done when a dispatch stops after three attempts.\n")},
		{"PROBLEM", problemFile, deliverable("PROBLEM", goodProblem)},
		{"RESEARCH", researchDeliverable, deliverable("RESEARCH", researchBody+"\nDecision: adapt\n")},
		{"DESIGN", "DESIGN-architecture.md", deliverable("DESIGN", goodArchitecture)},
		{"DESIGN", archFile, goodArchitecture},
		{"DESIGN", adrFile, goodADR},
		{"SPEC", specFile, deliverable("SPEC", goodEARS)},
		{"PLAN", planFile, deliverable("PLAN", goodPlan)},
		{"SETUP", setupFile, deliverable("SETUP", "# Setup\n\n1. Store the count.\n2. Read it before each launch.\n3. Add the wait.\n")},
		{"BUILD", evidenceFile, deliverable("BUILD", goodEvidence+soundRollback)},
		{"BUILD", "go.mod", "module example.test/retry\n\ngo 1.21\n"},
		{"BUILD", "retry.go", goodCode},
		{"BUILD", "retry_test.go", goodCodeTest},
		{"RETRO", retroFile, deliverable("RETRO", "# Retrospective\n\nThe wait was easy. Finding who owned the rate limit took a day.\n")},
	} {
		if reached(f.phase) {
			p.write(f.name, f.content)
		}
	}

	risk := c.risk
	if risk == "" {
		risk = status.RiskLevelM
	}
	projectType := status.ProjectTypeFeature
	if c.bugfix {
		projectType = status.ProjectTypeBugfix
	}
	st := status.NewStatusV2("retry-budget", projectType, risk)
	for i, phase := range status.AllPhases() {
		if i < at {
			st.UpdatePhase(phase, status.PhaseStatusCompleted, status.OutcomeSuccess)
		} else if i == at && !c.start {
			st.UpdatePhase(phase, status.PhaseStatusInProgress, "")
		}
	}
	if isAfterSpec(c.phase) && p.err == nil {
		snapshot, err := SpecSnapshot(p.dir)
		p.try(err)
		p.try(history.New(p.dir).AppendEvent(history.EventTypePhaseCompleted, status.PhaseV2Spec,
			map[string]any{SpecSnapshotKey: snapshot}))
	}
	p.runGit("init", "-q", root)
	p.commit("sound project")
	if c.change != nil {
		c.change(p)
	}
	return p, st
}

// runAblation puts a fresh copy of the case through its transition with the
// named gate off, or with every gate on when off is "".
func runAblation(git *gittest.Sandbox, root string, c ablationCase, off string) ablationRun {
	run := ablationRun{Case: c.name, Label: c.kind, GateOff: off, Took: map[string]time.Duration{}}
	p, st := newAblationProject(git, root, c)
	if p.err != nil {
		run.err = p.err
		return run
	}

	v := NewValidator(st)
	v.ledger.switchedOff = off
	v.ledger.observe = func(gate string, took time.Duration, err error) {
		run.Took[gate] += took
		if err != nil {
			run.RejectedBy = gate
		}
	}
	var rejection error
	if c.start {
		rejection = v.CanStartPhase(c.phase, p.dir)
	} else {
		rejection = v.CanCompletePhase(c.phase, p.dir, "")
	}
	if rejection != nil && run.RejectedBy == "" {
		run.err = fmt.Errorf("rejected outside the switchable gates: %w", rejection)
	}
	if rejection != nil {
		run.Reason = rejection.Error()
	}
	run.Verified = v.Ledger().Stamp()
	return run
}

// runCase returns the full run and, when a gate rejected the project, the run
// with that gate off.
func runCase(git *gittest.Sandbox, root string, c ablationCase) []ablationRun {
	runs := []ablationRun{runAblation(git, filepath.Join(root, "full"), c, "")}
	if gate := runs[0].RejectedBy; gate != "" {
		runs = append(runs, runAblation(git, filepath.Join(root, "off"), c, gate))
	}
	return runs
}

//go:embed testdata/research-valid-87.md
var ablationResearch string

var ablationResearchBody = sync.OnceValues(func() (string, error) {
	_, body, _, err := splitLeadingFrontmatter(ablationResearch)
	return body, err
})

// isolateAblation keeps runs away from the developer's Git config, telemetry
// file and review credentials, while Go keeps its real caches. It returns the
// sandbox that builds the fixture repositories.
func isolateAblation(t *testing.T) *gittest.Sandbox {
	t.Helper()
	for _, name := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} {
		out, err := exec.CommandContext(t.Context(), "go", "env", name).Output()
		if err != nil {
			t.Fatalf("go env %s: %v", name, err)
		}
		t.Setenv(name, strings.TrimSpace(string(out)))
	}
	// The validator starts its own Git processes, separate from the commands
	// used to create the fixture. Give both the same isolated environment.
	sandbox := gittest.New(t)
	for _, pair := range os.Environ() {
		name, _, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(name, "GIT_") {
			t.Setenv(name, "") // restore the inherited value at cleanup
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, pair := range sandbox.Env() {
		name, value, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(name, "GIT_") || name == "HOME" || name == "XDG_CONFIG_HOME" {
			t.Setenv(name, value)
		}
	}
	for name, value := range map[string]string{
		"GOWORK": "off", "GOFLAGS": "", "GOENV": "off",
		"ANTHROPIC_API_KEY": "", "ANTHROPIC_VERTEX_PROJECT_ID": "", "VERTEX_PROJECT_ID": "", "CLAUDE_CODE_USE_VERTEX": "",
	} {
		t.Setenv(name, value)
	}
	return sandbox
}

// approvingReviewers sets reviewer credentials and puts a reviewer that always
// approves first on PATH, so the checks behind the credentials run without a
// model call.
func approvingReviewers(t *testing.T) {
	t.Helper()
	installReviewResult(t, `{"personas":[{"name":"stand-in","findings":[],"summary":"approved"}]}`)
}

func installReviewResult(t *testing.T, response string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in reviewer is a shell script")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' \"$TEST_PERSONA_RESULT\"\n"
	t.Setenv("TEST_PERSONA_RESULT", response)
	if err := os.WriteFile(filepath.Join(bin, "multi-persona-review"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("ANTHROPIC_API_KEY", "stand-in")
}

func TestGateAblation(t *testing.T) {
	git := isolateAblation(t)
	cases := allAblationCases()
	results := make([][]ablationRun, len(cases))

	// Only selected subtests may build projects or contribute to the report.
	// Planning completions inspect the working tree. Keep every case that
	// changes process state sequential and bound the remaining Git work.
	t.Cleanup(func() { reportAblation(t, cases, results) })
	slots := make(chan struct{}, max(2, runtime.NumCPU()/2))
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var runs []ablationRun
			if (c.start || !isPhaseForbiddenForCode(c.phase)) && !c.reviewers && !c.fromRoot {
				t.Parallel()
				slots <- struct{}{}
				defer func() { <-slots }()
				runs = runCase(git, t.TempDir(), c)
			} else {
				if c.reviewers {
					approvingReviewers(t)
				}
				runs = runCaseFromItsDirectory(t, git, c)
			}
			checkAblation(t, c, runs)
			if !t.Failed() {
				results[i] = runs // Only verified comparisons contribute to the table and artifact.
			}
		})
	}
}

// runCaseFromItsDirectory runs a case with the working directory an operator
// would use, because the phase-boundary gate resolves paths against it.
func runCaseFromItsDirectory(t *testing.T, git *gittest.Sandbox, c ablationCase) []ablationRun {
	t.Helper()
	runs := make([]ablationRun, 0, 2)
	off := ""
	for {
		root := t.TempDir()
		dir := filepath.Join(root, "wf", "retry-budget")
		if c.fromRoot {
			dir = root
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Chdir(dir)
		run := runAblation(git, root, c, off)
		runs = append(runs, run)
		if off != "" || run.RejectedBy == "" {
			return runs
		}
		off = run.RejectedBy
	}
}

func checkAblation(t *testing.T, c ablationCase, runs []ablationRun) {
	t.Helper()
	for _, run := range runs {
		if _, unnamed := run.Took[""]; unnamed {
			t.Error("timing data contains an unnamed gate")
		}
		if run.err != nil {
			t.Fatalf("gate off %q: %v", run.GateOff, run.err)
		}
		prefix, marked := strings.CutPrefix(run.Verified, "gate-off=")
		if marked != (run.GateOff != "") || (marked && !strings.HasPrefix(prefix, run.GateOff+"; ")) {
			t.Errorf("gate off %q: the record says %q", run.GateOff, run.Verified)
		}
		entries := strings.Split(run.Verified, "; ")
		if marked && slices.Contains(entries, run.GateOff+"=passed") {
			t.Errorf("disabled gate %s recorded a pass in %q", run.GateOff, run.Verified)
		}
		for _, want := range c.wantVerified {
			if !slices.Contains(entries, want) {
				t.Errorf("gate off %q: missing verification %q in %q", run.GateOff, want, run.Verified)
			}
		}
	}
	if got := runs[0].RejectedBy; got != c.caught {
		t.Fatalf("full run: rejected by %q, label says %q; if the gate changed on purpose, update the label", got, c.caught)
	}
	if c.caught == "" {
		return
	}
	if c.why == "" || !strings.Contains(runs[0].Reason, c.why) {
		t.Errorf("rejected for another reason than %q: %s", c.why, runs[0].Reason)
	}
	if len(runs) != 2 || runs[1].GateOff != c.caught {
		t.Fatalf("missing rerun with %s off", c.caught)
	}
	if runs[1].RejectedBy != c.backup {
		t.Errorf("with %s off: rejected by %q, label says %q", c.caught, runs[1].RejectedBy, c.backup)
	} else if c.backup != "" && (c.backupWhy == "" || !strings.Contains(runs[1].Reason, c.backupWhy)) {
		t.Errorf("with %s off: expected backup %s to reject for %q, got %s", c.caught, c.backup, c.backupWhy, runs[1].Reason)
	}
}

func TestCompletionInitializesMissingLedger(t *testing.T) {
	v := &Validator{}
	if err := v.CanCompletePhase("UNKNOWN", t.TempDir(), ""); err == nil {
		t.Fatal("invalid phase was accepted")
	}
	if v.Ledger() == nil || v.Ledger().Stamp() != "none" {
		t.Fatal("invalid phase should leave an empty verification record")
	}
}

func TestAblationIgnoresParentGitEnvironment(t *testing.T) {
	outside := t.TempDir()
	t.Setenv("GIT_DIR", filepath.Join(outside, "absent.git"))
	t.Setenv("GIT_WORK_TREE", outside)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(outside, "index"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(outside, "config"))
	git := isolateAblation(t)
	repo := git.NewRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "new.go"), []byte("package demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := validateGitCommitStatus(repo, "BUILD"); err == nil || !strings.Contains(err.Error(), "new.go") {
		t.Fatalf("validator did not detect the fixture repository's untracked code: %v", err)
	}
}

type gateTally struct {
	onlySubstance, onlyForm, backedUp, through, falseAlarm int
	longest                                                time.Duration
	missed                                                 []string
}

func TestAblationReportOmitsIncompleteComparisons(t *testing.T) {
	cases := []ablationCase{
		{name: "setup failed", kind: substance, aim: GateTests},
		{name: "missing rerun", kind: substance, aim: GateTests},
		{name: "wrong rerun", kind: substance, aim: GateTests},
		{name: "rerun failed", kind: substance, aim: GateTests},
		{name: "finished", kind: sound},
	}
	reportAblation(t, cases, [][]ablationRun{
		{{Case: "setup failed", err: errors.New("fixture failed")}},
		{{Case: "missing rerun", RejectedBy: GateTests}},
		{{Case: "wrong rerun", RejectedBy: GateTests}, {Case: "wrong rerun", GateOff: GateBuild}},
		{{Case: "rerun failed", RejectedBy: GateTests}, {Case: "rerun failed", GateOff: GateTests, err: errors.New("rerun failed")}},
		{{Case: "finished", Label: sound, Verified: "none"}},
	})
	data, err := os.ReadFile(filepath.Join(t.ArtifactDir(), "gate-ablation.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var result ablationRun
	if err := json.Unmarshal(data, &result); err != nil || result.Case != "finished" {
		t.Fatalf("report should contain just the complete comparison, got %s", data)
	}
}

func TestAblatingFrontmatterStillChecksValidMetadata(t *testing.T) {
	project := &ablationProject{dir: t.TempDir()}
	project.writeAgainstMethod("# Method\n\nDescribe the problem.\n")
	project.write(methodFile, "# Method\n\nDescribe the problem and its cost.\n")
	if project.err != nil {
		t.Fatal(project.err)
	}
	ledger := &GateLedger{switchedOff: gateFrontmatter}
	err := validateMethodologyFreshness(project.dir, "PROBLEM", "", ledger)
	if err == nil || !strings.Contains(err.Error(), "hash mismatch") {
		t.Fatalf("the independent methodology check did not detect stale evidence: %v", err)
	}
}

// reportAblation writes one record per run and prints the per-gate table.
func reportAblation(t *testing.T, cases []ablationCase, results [][]ablationRun) {
	t.Helper()
	tallies := map[string]*gateTally{}
	for _, gate := range switchableGates {
		tallies[gate] = &gateTally{}
	}
	var records strings.Builder
	executed := 0
	for i, c := range cases {
		// A failed fixture or incomplete comparison is a test failure, never
		// evidence that a defect passed or that only one gate stopped it.
		rows := results[i]
		if len(rows) == 0 || slices.ContainsFunc(rows, func(run ablationRun) bool { return run.err != nil }) {
			continue
		}
		caught := rows[0].RejectedBy
		if rows[0].GateOff != "" || (caught == "" && len(rows) != 1) ||
			(caught != "" && (len(rows) != 2 || rows[1].GateOff != caught)) {
			continue
		}
		executed++
		for _, run := range rows {
			line, err := json.Marshal(run)
			if err != nil {
				t.Fatal(err)
			}
			records.Write(append(line, '\n'))
			for gate, took := range run.Took {
				if tl := tallies[gate]; tl != nil {
					tl.longest = max(tl.longest, took)
				}
			}
		}
		switch {
		case caught == "" && c.kind != sound:
			tallies[c.aim].through++
			tallies[c.aim].missed = append(tallies[c.aim].missed, c.name)
		case caught == "":
		case tallies[caught] == nil:
			t.Errorf("unlisted rejection by %q for %q", caught, c.name)
		case c.kind == sound:
			tallies[caught].falseAlarm++
		case len(rows) == 2 && rows[1].RejectedBy != "":
			tallies[caught].backedUp++
		case c.kind == form:
			tallies[caught].onlyForm++
		default:
			tallies[caught].onlySubstance++
		}
	}
	if err := os.WriteFile(filepath.Join(t.ArtifactDir(), "gate-ablation.jsonl"), []byte(records.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	var table strings.Builder
	tw := tabwriter.NewWriter(&table, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "Gate\tOnly it stops: substance\tOnly it stops: form\tAnother gate also stops\tGets through\tFalse alarms\tLongest run")
	for _, gate := range switchableGates {
		tl := tallies[gate]
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\t%s\n", gate, tl.onlySubstance, tl.onlyForm, tl.backedUp, tl.through, tl.falseAlarm, tl.longest.Round(10*time.Microsecond))
	}
	if err := tw.Flush(); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d labeled projects\n%s", executed, table.String())
	for _, gate := range switchableGates {
		if missed := tallies[gate].missed; len(missed) > 0 {
			t.Logf("gets past %s: %s", gate, strings.Join(missed, "; "))
		}
	}
}

// TestAblationCoversEveryGate fails when a gate is added without a labeled
// defect for it, so a new gate cannot skip the comparison.
func TestAblationCoversEveryGate(t *testing.T) {
	aimed, rejects := map[string]bool{}, map[string]bool{}
	for _, c := range allAblationCases() {
		if c.kind == sound && c.aim == "" {
			continue // Generic phase-transition controls have no target.
		}
		if !slices.Contains(switchableGates, c.aim) {
			t.Errorf("%s: aims at unknown gate %q", c.name, c.aim)
		}
		if c.kind != sound {
			aimed[c.aim] = true
			rejects[c.caught], rejects[c.backup] = true, true
		}
	}
	for _, gate := range switchableGates {
		if !aimed[gate] {
			t.Errorf("gate %s has no labeled defect", gate)
		}
		// An earlier gate can catch the same defect first. The rerun
		// must then observe the backup rejection or fail checkAblation.
		if !rejects[gate] {
			t.Errorf("gate %s has no expected rejection", gate)
		}
	}
	for gate := range gatesRunByTheValidator(t) {
		if !slices.Contains(switchableGates, gate) {
			t.Errorf("gate constant %s is not in switchableGates", gate)
		}
	}
}

// TestPersonaReviewStaysEnabled exercises the whole PLAN transition. The
// persona outcome must be recorded even when the diagnostic requests it off.
func TestPersonaReviewStaysEnabled(t *testing.T) {
	git := isolateAblation(t)
	approvingReviewers(t)
	root := t.TempDir()
	t.Chdir(root)
	run := runAblation(git, root, ablationCase{phase: "PLAN", kind: sound}, GateReview)
	if run.err != nil || run.RejectedBy != "" || !strings.Contains(run.Verified, "review=passed") {
		t.Fatalf("expected a completed review, got %+v", run)
	}
}

// TestPlanDiagnosticHonorsRejection verifies the decision after review, in
// addition to the successful review stamp checked above.
func TestPlanDiagnosticHonorsRejection(t *testing.T) {
	git := isolateAblation(t)
	installReviewResult(t, `{"personas":[{"name":"stand-in","findings":[{"severity":"HIGH","message":"plan is missing a recovery strategy"}],"summary":"revise"}]}`)
	root := t.TempDir()
	t.Chdir(root)
	for _, off := range []string{"", GateReview} {
		run := runAblation(git, t.TempDir(), ablationCase{phase: "PLAN", kind: sound}, off)
		if run.err == nil || !strings.Contains(run.Reason, "Gate BLOCKED") || strings.Contains(run.Verified, "review=passed") {
			t.Errorf("review rejection did not block PLAN with diagnostic %q: %+v", off, run)
		}
	}
}

func TestSwitchedOffGateStaysOnTheRecord(t *testing.T) {
	l := (&GateLedger{switchedOff: GateTests}).next()
	ran := false
	if err := l.run(GateTests, func() error { ran = true; return errors.New("no") }); err != nil || ran {
		t.Errorf("switched-off gate ran = %v, err = %v", ran, err)
	}
	if err := l.run(GateBuild, func() error { return errors.New("no") }); err == nil {
		t.Error("a gate other than the switched-off one did not run")
	}
	l.pass(GateBuild, "")
	if got, want := l.Stamp(), "gate-off=tests; build=passed"; got != want {
		t.Errorf("Stamp() = %q, want %q", got, want)
	}
}

// TestAblationGuardRejectsIntroducedOverrides checks that shipped code can
// propagate an existing ledger but cannot manufacture an ablation.
func TestAblationGuardRejectsIntroducedOverrides(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		bad        bool
	}{
		{"ordinary init", "var x = GateLedger{}", false},
		{"keyed", `var x = GateLedger{switchedOff:"tests"}`, true},
		{"positional", `var x = GateLedger{nil,"tests",nil}`, true},
		{"field pointer", `func f(l *GateLedger) { x:=&l.switchedOff;*x="tests" }`, true},
		{"parenthesized write", `func f(l *GateLedger) { (l.switchedOff)="tests" }`, true},
		{"slice element", `var x = []GateLedger{{nil,"tests",nil}}`, true},
		{"map element", `var x = map[int]*GateLedger{1:{nil,"tests",nil}}`, true},
		{"array element", `var x = [1]*GateLedger{{nil,"tests",nil}}`, true},
		{"other type", `var x = []string{"tests"}`, false},
		{"unrelated next", `func next(l *GateLedger) { l.switchedOff="tests" }`, true},
		{"overridden next", `func (l *GateLedger) next() GateLedger { return GateLedger{switchedOff:"tests"} }`, true},
		{"read only", "func next(l *GateLedger) string {return l.switchedOff}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "fixture.go", "package validator\n"+tc.code, 0)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(ablationOverrides(file)) > 0; got != tc.bad {
				t.Fatalf("override detected=%t, want %t", got, tc.bad)
			}
		})
	}
}

func TestNoShippedCodeSwitchesAGateOff(t *testing.T) {
	forEachShippedFile(t, func(fset *token.FileSet, file *ast.File) {
		for _, pos := range ablationOverrides(file) {
			t.Errorf("%s: shipped code sets switchedOff", fset.Position(pos))
		}
	})
}

// ablationOverrides finds field writes and pointer escapes. For a literal, infer
// the types of nested elements whose Go syntax leaves the type implicit.
func ablationOverrides(file *ast.File) []token.Pos {
	var findings []token.Pos
	checkWrite := func(expr ast.Expr) {
		if sel, ok := ast.Unparen(expr).(*ast.SelectorExpr); ok && sel.Sel.Name == "switchedOff" {
			findings = append(findings, sel.Pos())
		}
	}
	implicit := make(map[ast.Expr]ast.Expr)
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.CompositeLit:
			typ := n.Type
			if typ == nil {
				typ = implicit[n]
			}
			if ptr, ok := typ.(*ast.StarExpr); ok {
				typ = ptr.X
			}
			switch t := typ.(type) {
			case *ast.Ident:
				if t.Name == "GateLedger" && len(n.Elts) > 0 {
					if _, keyed := n.Elts[0].(*ast.KeyValueExpr); !keyed {
						findings = append(findings, n.Pos())
					}
				}
			case *ast.ArrayType:
				for _, el := range n.Elts {
					if pair, ok := el.(*ast.KeyValueExpr); ok {
						el = pair.Value
					}
					implicit[el] = t.Elt
				}
			case *ast.MapType:
				for _, el := range n.Elts {
					if pair, ok := el.(*ast.KeyValueExpr); ok {
						implicit[pair.Value] = t.Value
					}
				}
			}
		case *ast.KeyValueExpr:
			if key, ok := n.Key.(*ast.Ident); ok && key.Name == "switchedOff" {
				findings = append(findings, n.Pos())
			}
		case *ast.AssignStmt:
			for _, lhs := range n.Lhs {
				checkWrite(lhs)
			}
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				checkWrite(n.X)
			}
		}
		return true
	})
	return findings
}

// gatesRunByTheValidator returns the name constant passed to every ledger.run
// call in shipped code, resolved to its value.
func gatesRunByTheValidator(t *testing.T) map[string]bool {
	t.Helper()
	values, used := map[string]string{}, map[string]bool{}
	forEachShippedFile(t, func(fset *token.FileSet, file *ast.File) {
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ValueSpec:
				for i, name := range n.Names {
					if i < len(n.Values) {
						if lit, ok := n.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							if value, err := strconv.Unquote(lit.Value); err == nil {
								values[name.Name] = value
							}
						}
					}
				}
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "run" && len(n.Args) == 2 {
					arg := ast.Unparen(n.Args[0])
					if name, ok := arg.(*ast.Ident); ok {
						used[name.Name] = true
					} else if !isDocumentGateCall(arg) {
						t.Errorf("%s: expected a named gate or docQualityGate", fset.Position(arg.Pos()))
					}
				}
			}
			return true
		})
	})
	gates := map[string]bool{}
	for _, phase := range status.AllPhases() {
		if gate := docQualityGate(phase); gate != "" {
			gates[gate] = true
		}
	}
	for name := range used {
		gates[values[name]] = true
	}
	return gates
}

func isDocumentGateCall(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	name, ok := ast.Unparen(call.Fun).(*ast.Ident)
	return ok && name.Name == "docQualityGate"
}

func forEachShippedFile(t *testing.T, visit func(*token.FileSet, *ast.File)) {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		visit(fset, file)
	}
}

// Go settings saved with "go env -w" must not decide which sample tests run.
func TestAblationIgnoresSavedGoFlags(t *testing.T) {
	saved := filepath.Join(t.TempDir(), "go.env")
	if err := os.WriteFile(saved, []byte("GOFLAGS=-run=^TestUnrelated$\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOENV", saved)
	git := isolateAblation(t)
	for _, c := range allAblationCases() {
		if c.name == "tests fail" {
			checkAblation(t, c, runCase(git, t.TempDir(), c))
			return
		}
	}
	t.Fatal(`no sample named "tests fail"`)
}
