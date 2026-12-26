package validator

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/boundedexec"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// minWaiverWords is the least a fail-first waiver can say and still explain
// why no test can show the bug.
const minWaiverWords = 8

// failFirstAction is the phase text every fail-first ValidationError carries.
const failFirstAction = "complete BUILD"

const failFirstFormat = `Add this section to BUILD-evidence.md:

## Fail-first proof

- Repo: <path to the worktree that holds the fix; default: this session's repository>
- Base: <branch or commit without the fix; default: origin's default branch>
- Test: ./path/to/package TestThatShowsTheBug

Wayfinder runs each test itself: it must fail on the base and pass on HEAD.
If no Go test can show the bug, replace those lines with
- Waived: <why, in at least 8 words>`

var (
	failFirstHeadingRe = regexp.MustCompile(`(?i)^(#{1,6})\s+fail-first proof\b`)
	failFirstFieldRe   = regexp.MustCompile(`(?i)^\s*(?:[-*]\s+)?(repo|base|test|waived)\s*:\s*(\S.*?)\s*$`)

	// These values are written by an agent and become process arguments, so
	// each pattern admits only the shapes the gate needs. None can start with
	// a dash, and a package can neither leave the repository nor be a pattern.
	failFirstPackageRe = regexp.MustCompile(`^\.(?:/[\pL\pN_][\pL\pN_.\-]*)*$`)
	failFirstTestRe    = regexp.MustCompile(`^Test[\pL\pN_]*(?:/[^\s/]+)*$`)
	failFirstBaseRe    = regexp.MustCompile(`^[\pL\pN_][\pL\pN_./@{}^~\-]*$`)
)

// failFirstDeclaration is what a BUILD deliverable says about the proof. It is
// a request for the gate to run, never evidence that anything was run.
type failFirstDeclaration struct {
	repo   string
	base   string
	waived string
	tests  []failFirstTest
}

// failFirstTest names one test that shows the bug.
type failFirstTest struct {
	pkg  string // "./"-relative to the declared repo path
	name string // TestName, optionally TestName/subtest
}

func (t failFirstTest) String() string { return t.pkg + " " + t.name }

// failFirstSectionName is the heading the proof is declared under.
const failFirstSectionName = "Fail-first proof"

// code is the Repo and Base the declaration names.
func (d failFirstDeclaration) code() declaredCode {
	return declaredCode{section: failFirstSectionName, repo: d.repo, base: d.base}
}

// validateFailFirstProof requires a bug-fix BUILD to prove its fix: every
// declared test must fail on the code without the fix and pass with it. A test
// that passes both ways shows nothing about the bug.
func validateFailFirstProof(projectDir, phaseName string, st *status.StatusV2, ledger *GateLedger) error {
	if phaseName != status.PhaseV2Build || st == nil || st.ProjectType != status.ProjectTypeBugfix {
		return nil
	}
	declaration, err := readFailFirstDeclaration(projectDir)
	if err != nil {
		return err
	}
	if declaration.waived != "" {
		fmt.Fprintf(os.Stderr, "⚠️  Fail-first proof waived: %s\n", declaration.waived)
		ledger.skip(GateFailFirst, "waived: "+declaration.waived)
		return nil
	}
	// A Code change section names the same repository for every BUILD check,
	// so the proof falls back to it before the session's repository.
	codeChange, err := readCodeChangeDeclaration(projectDir)
	if err != nil {
		return err
	}
	repo, err := resolveCodeRepo(projectDir, st.Repository, declaration.code(), codeChange.code)
	if err != nil {
		return err
	}
	base := declaredBase(declaration.code(), codeChange.code)
	prover := failFirstProver{testTimeout: failFirstTestTimeout, runTimeout: failFirstRunTimeout}
	if err := untilInterrupted(func(ctx context.Context) error {
		return prover.prove(ctx, repo, base, declaration.tests)
	}); err != nil {
		return err
	}
	ledger.pass(GateFailFirst, "")
	return nil
}

// untilInterrupted runs prove with a context that ends when a signal asks
// Wayfinder to stop, then ends Wayfinder with that signal. The tests run in
// their own process group, which an interrupt from the terminal does not reach,
// so prove has to stop them and remove the scratch folder first.
func untilInterrupted(prove func(context.Context) error) error {
	stopSignals := []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}
	arrived := make(chan os.Signal, 1) // the context does not say which signal it was
	signal.Notify(arrived, stopSignals...)
	ctx, stop := signal.NotifyContext(context.Background(), stopSignals...)
	err := prove(ctx)
	stop()
	signal.Stop(arrived)
	select {
	case sig := <-arrived:
		boundedexec.EndWithSignal(sig)
	default:
	}
	return err
}

// readFailFirstDeclaration finds the first BUILD-*.md with a Fail-first proof
// section and parses it.
func readFailFirstDeclaration(projectDir string) (failFirstDeclaration, error) {
	section, found, err := readBuildSection(projectDir, failFirstHeadingRe)
	if err != nil {
		return failFirstDeclaration{}, err
	}
	if !found {
		return failFirstDeclaration{}, NewValidationError(failFirstAction,
			"bugfix BUILD has no Fail-first proof section", failFirstFormat)
	}
	return parseFailFirstSection(section)
}

func parseFailFirstSection(lines []string) (failFirstDeclaration, error) {
	var declaration failFirstDeclaration
	reject := func(reason string) (failFirstDeclaration, error) {
		return failFirstDeclaration{}, NewValidationError(failFirstAction, reason, failFirstFormat)
	}
	for _, line := range lines {
		field := failFirstFieldRe.FindStringSubmatch(strings.NewReplacer("`", "", "**", "").Replace(line))
		if field == nil {
			continue
		}
		value := field[2]
		switch strings.ToLower(field[1]) {
		case "repo":
			declaration.repo = value
		case "base":
			if !failFirstBaseRe.MatchString(value) {
				return reject(fmt.Sprintf("Fail-first proof Base %q is not a branch or commit", value))
			}
			declaration.base = value
		case "waived":
			declaration.waived = value
		case "test":
			parts := strings.Fields(value)
			if len(parts) != 2 || !failFirstPackageRe.MatchString(parts[0]) || strings.Contains(parts[0], "...") || !failFirstTestRe.MatchString(parts[1]) {
				return reject(fmt.Sprintf("Fail-first proof Test %q is not one ./package and one TestName", value))
			}
			declaration.tests = append(declaration.tests, failFirstTest{pkg: parts[0], name: parts[1]})
		}
	}
	if problem := declaration.problem(); problem != "" {
		return reject(problem)
	}
	return declaration, nil
}

// problem says why a parsed declaration cannot be acted on, or "".
func (d failFirstDeclaration) problem() string {
	words := len(strings.Fields(d.waived))
	switch {
	case words == 0 && len(d.tests) == 0:
		return "Fail-first proof section names no test"
	case words > 0 && len(d.tests) > 0:
		return "Fail-first proof both names a test and waives the proof"
	case words > 0 && words < minWaiverWords:
		return fmt.Sprintf("Fail-first proof waiver is too thin (%d words < %d)", words, minWaiverWords)
	}
	return ""
}

func isDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
