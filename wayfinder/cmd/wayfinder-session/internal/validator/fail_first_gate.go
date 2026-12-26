package validator

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/vbonnet/dear-agent/internal/markdownvisible"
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
	repo, err := resolveFailFirstRepo(projectDir, declaration.repo, st.Repository)
	if err != nil {
		return err
	}
	prover := failFirstProver{testTimeout: failFirstTestTimeout, runTimeout: failFirstRunTimeout}
	if err := untilInterrupted(func(ctx context.Context) error {
		return prover.prove(ctx, repo, declaration.base, declaration.tests)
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
	matches, err := filepath.Glob(filepath.Join(projectDir, status.PhaseV2Build+"-*.md"))
	if err != nil {
		return failFirstDeclaration{}, fmt.Errorf("failed to search for BUILD deliverable: %w", err)
	}
	for _, path := range matches {
		data, err := os.ReadFile(path)
		if err != nil {
			return failFirstDeclaration{}, NewValidationError(failFirstAction,
				fmt.Sprintf("failed to read %s: %v", filepath.Base(path), err),
				"Check file permissions and try again")
		}
		if section, found := failFirstSection(data); found {
			return parseFailFirstSection(section)
		}
	}
	return failFirstDeclaration{}, NewValidationError(failFirstAction,
		"bugfix BUILD has no Fail-first proof section", failFirstFormat)
}

// failFirstSection returns the visible lines under the Fail-first proof
// heading, up to the next heading of the same or a higher level. Comments and
// code blocks are not visible, so a template or an example is not a claim.
func failFirstSection(content []byte) ([]string, bool) {
	var section []string
	level := 0
	for _, line := range markdownvisible.Lines(content) {
		if !line.Visible {
			continue
		}
		if level == 0 {
			if heading := failFirstHeadingRe.FindStringSubmatch(line.Text); heading != nil {
				level = len(heading[1])
			}
			continue
		}
		if heading := anyHeadingRe.FindStringSubmatch(line.Text); heading != nil && len(heading[1]) <= level {
			break
		}
		section = append(section, line.Text)
	}
	return section, level > 0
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

// resolveFailFirstRepo picks the directory the tests run in: the declared
// path, else the session's repository when that is a local path, else the
// project directory. Wayfinder run artifacts usually live outside the
// repository being fixed, so the project directory is only the last resort.
func resolveFailFirstRepo(projectDir, declared, sessionRepository string) (string, error) {
	if declared != "" {
		path, err := resolvePhaseEngramPath(projectDir, declared)
		if err == nil && isDirectory(path) {
			return path, nil
		}
		return "", NewValidationError(failFirstAction,
			fmt.Sprintf("Fail-first proof Repo %q is not a directory", declared),
			"Point Repo at the local worktree that holds the fix")
	}
	if sessionRepository != "" {
		if path, err := resolvePhaseEngramPath(projectDir, sessionRepository); err == nil && isDirectory(path) {
			return path, nil
		}
	}
	return projectDir, nil
}

func isDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
