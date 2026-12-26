package validator

import (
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

	research, err := os.ReadFile(filepath.Join(ablationPackageDir, "testdata", "research-valid-87.md"))
	p.try(err)
	_, researchBody, _, err := splitLeadingFrontmatter(string(research))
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

var ablationPackageDir = func() string {
	dir, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	return dir
}()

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
	home := t.TempDir()
	for name, value := range map[string]string{
		"HOME": home, "XDG_CONFIG_HOME": home, "GIT_CONFIG_NOSYSTEM": "1",
		"GOWORK": "off", "GOFLAGS": "",
		"ANTHROPIC_API_KEY": "", "ANTHROPIC_VERTEX_PROJECT_ID": "", "VERTEX_PROJECT_ID": "",
	} {
		t.Setenv(name, value)
	}
	return gittest.New(t)
}

// approvingReviewers sets reviewer credentials and puts a reviewer that always
// approves first on PATH, so the checks behind the credentials run without a
// model call.
func approvingReviewers(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in reviewer is a shell script")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\necho '{\"personas\":[{\"name\":\"stand-in\",\"findings\":[],\"summary\":\"approved\"}]}'\n"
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

	// BUILD completions compile and test a module, so they run side by side.
	// The other transitions depend on the working directory and are quick.
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(2, runtime.NumCPU()/2))
	for i, c := range cases {
		if c.phase == "BUILD" && !c.start {
			root := t.TempDir()
			wg.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				results[i] = runCase(git, root, c)
			})
		}
	}
	wg.Wait()

	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if results[i] == nil {
				if c.reviewers {
					approvingReviewers(t)
				}
				results[i] = runCaseFromItsDirectory(t, git, c)
			}
			checkAblation(t, c, results[i])
		})
	}
	reportAblation(t, cases, results)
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
		if run.err != nil {
			t.Fatalf("gate off %q: %v", run.GateOff, run.err)
		}
		marked := strings.HasPrefix(run.Verified, "gate-off="+run.GateOff+"; ")
		if (run.GateOff != "") != marked {
			t.Errorf("gate off %q: the record says %q", run.GateOff, run.Verified)
		}
	}
	if got := runs[0].RejectedBy; got != c.caught {
		t.Fatalf("full run: rejected by %q, label says %q; if the gate changed on purpose, update the label", got, c.caught)
	}
	if c.caught != "" && (c.why == "" || !strings.Contains(runs[0].Reason, c.why)) {
		t.Errorf("rejected for another reason than %q: %s", c.why, runs[0].Reason)
	}
	if len(runs) == 2 && runs[1].RejectedBy != c.backup {
		t.Errorf("with %s off: rejected by %q, label says %q", c.caught, runs[1].RejectedBy, c.backup)
	}
}

type gateTally struct {
	onlySubstance, onlyForm, backedUp, through, falseAlarm int
	longest                                                time.Duration
	missed                                                 []string
}

// reportAblation writes one record per run and prints the per-gate table.
func reportAblation(t *testing.T, cases []ablationCase, results [][]ablationRun) {
	t.Helper()
	tallies := map[string]*gateTally{}
	for _, gate := range switchableGates {
		tallies[gate] = &gateTally{}
	}
	var records strings.Builder
	for i, c := range cases {
		for _, run := range results[i] {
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
		case c.caught == "" && c.kind != sound:
			tallies[c.aim].through++
			tallies[c.aim].missed = append(tallies[c.aim].missed, c.name)
		case c.caught == "":
		case c.kind == sound:
			tallies[c.caught].falseAlarm++
		case c.backup != "":
			tallies[c.caught].backedUp++
		case c.kind == form:
			tallies[c.caught].onlyForm++
		default:
			tallies[c.caught].onlySubstance++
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
	t.Logf("%d labeled projects\n%s", len(cases), table.String())
	for _, gate := range switchableGates {
		if missed := tallies[gate].missed; len(missed) > 0 {
			t.Logf("gets past %s: %s", gate, strings.Join(missed, "; "))
		}
	}
}

// TestAblationCoversEveryGate fails when a gate is added without a labeled
// defect for it, so a new gate cannot skip the comparison.
func TestAblationCoversEveryGate(t *testing.T) {
	aimed := map[string]bool{}
	for _, c := range ablationCases {
		if !slices.Contains(switchableGates, c.aim) {
			t.Errorf("%s: aims at unknown gate %q", c.name, c.aim)
		}
		aimed[c.aim] = true
	}
	for _, gate := range switchableGates {
		if !aimed[gate] {
			t.Errorf("gate %s has no labeled defect", gate)
		}
	}
	for gate := range gatesRunByTheValidator(t) {
		if !slices.Contains(switchableGates, gate) {
			t.Errorf("gate constant %s is not in switchableGates", gate)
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

// TestNoShippedCodeSwitchesAGateOff pins WFVALID-38. The only non-test code
// that may set the field is next, which carries it from one ledger to another.
func TestNoShippedCodeSwitchesAGateOff(t *testing.T) {
	forEachShippedFile(t, func(fset *token.FileSet, file *ast.File) {
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "next" {
				continue
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.KeyValueExpr:
					if key, ok := n.Key.(*ast.Ident); ok && key.Name == "switchedOff" {
						t.Errorf("%s: shipped code sets switchedOff", fset.Position(n.Pos()))
					}
				case *ast.AssignStmt:
					for _, lhs := range n.Lhs {
						if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "switchedOff" {
							t.Errorf("%s: shipped code sets switchedOff", fset.Position(n.Pos()))
						}
					}
				}
				return true
			})
		}
	})
}

// gatesRunByTheValidator returns the name constant passed to every ledger.run
// call in shipped code, resolved to its value.
func gatesRunByTheValidator(t *testing.T) map[string]bool {
	t.Helper()
	values, used := map[string]string{}, map[string]bool{}
	forEachShippedFile(t, func(_ *token.FileSet, file *ast.File) {
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ValueSpec:
				for i, name := range n.Names {
					if i < len(n.Values) {
						if lit, ok := n.Values[i].(*ast.BasicLit); ok {
							values[name.Name] = strings.Trim(lit.Value, `"`)
						}
					}
				}
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "run" && len(n.Args) == 2 {
					if arg, ok := n.Args[0].(*ast.Ident); ok {
						used[arg.Name] = true
					}
				}
			}
			return true
		})
	})
	gates := map[string]bool{docQualityGate("DESIGN"): true, docQualityGate("SPEC"): true, docQualityGate("PLAN"): true}
	for name := range used {
		gates[values[name]] = true
	}
	return gates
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
