package validator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/boundedexec"
)

const (
	failFirstTestTimeout = 5 * time.Minute  // go test's own limit, after which the test binary ends itself
	failFirstRunTimeout  = 10 * time.Minute // limit on one go test command, compilation included
	failFirstGitTimeout  = 2 * time.Minute
	failFirstWaitDelay   = 5 * time.Second
	maxFailFirstOutput   = 4000 // bytes of test output shown to the user
	maxFailFirstLine     = 1 << 20
)

// failFirstProver runs tests against committed code in a throwaway copy, so the
// user's worktree, index, and worktree list are never touched.
type failFirstProver struct {
	testTimeout time.Duration
	runTimeout  time.Duration
}

// prove checks that each test passes on HEAD and fails on the merge base of
// HEAD and baseRef once HEAD's test files are laid over it.
func (p failFirstProver) prove(ctx context.Context, repo, baseRef string, tests []failFirstTest) error {
	source, err := openFailFirstSource(ctx, repo, baseRef)
	if err != nil {
		return err
	}
	scratch, err := newFailFirstScratch()
	if err != nil {
		return err
	}
	defer scratch.remove()
	declaredIn := make(map[failFirstTest][]string, len(tests))

	// HEAD goes first: a misspelled or broken test is clearer to report there
	// than as a missing failure on the base.
	for _, test := range tests {
		if err := scratch.prepare(ctx, source, source.head, nil); err != nil {
			return err
		}
		declaredIn[test] = filesDeclaring(scratch.repo(), source.prefix, test)
		run, err := p.run(ctx, scratch, source.prefix, test, "on HEAD")
		if err != nil {
			return err
		}
		if run.outcome != testPassed {
			return headError(test, source, run)
		}
	}
	for _, test := range tests {
		run, err := p.runOnBase(ctx, scratch, source, test, declaredIn[test])
		if err != nil {
			return err
		}
		if run.outcome != testFailed && run.outcome != testPackageFailed {
			return baseError(test, source, run)
		}
		// Show why it failed: only a reader can tell the bug from an unrelated failure.
		fmt.Fprintf(os.Stderr, "✓ Fail-first proof: %s passes on %.12s and fails on %.12s%s:\n    %s\n",
			test, source.head, source.base, run.note, strings.ReplaceAll(run.output, "\n", "\n    "))
	}
	return nil
}

// runOnBase runs test on the base with HEAD's test files. In Go one test file
// that uses something the fix added stops its whole package from building, and
// fixes usually bring such tests along. If that happens, the test gets a second
// chance with only the file that declares it.
func (p failFirstProver) runOnBase(ctx context.Context, scratch failFirstScratch, source failFirstSource, test failFirstTest, declaredIn []string) (failFirstRun, error) {
	onlyThisTest := func(path string) bool { return isTestdata(path) || slices.Contains(declaredIn, path) }
	if err := scratch.prepare(ctx, source, source.base, isGoTestFile); err != nil {
		return failFirstRun{}, err
	}
	run, err := p.run(ctx, scratch, source.prefix, test, "without the fix")
	if err != nil || run.outcome != testDidNotBuild {
		return run, err
	}
	if err := scratch.prepare(ctx, source, source.base, onlyThisTest); err != nil {
		return failFirstRun{}, err
	}
	run, err = p.run(ctx, scratch, source.prefix, test, "without the fix, with the base's other test files")
	run.note = " with the base's other test files, because HEAD's do not build there"
	return run, err
}

// filesDeclaring lists the checked-out test files that declare test, as
// slash-separated paths from the top of the clone.
func filesDeclaring(clone, prefix string, test failFirstTest) []string {
	name, _, _ := strings.Cut(test.name, "/")
	matches, err := filepath.Glob(filepath.Join(clone, prefix, test.pkg, "*_test.go"))
	if err != nil {
		return nil
	}
	var files []string
	for _, path := range matches {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil || !declaresFunction(file, name) {
			continue
		}
		if relative, err := filepath.Rel(clone, path); err == nil {
			files = append(files, filepath.ToSlash(relative))
		}
	}
	return files
}

func declaresFunction(file *ast.File, name string) bool {
	return slices.ContainsFunc(file.Decls, func(decl ast.Decl) bool {
		function, ok := decl.(*ast.FuncDecl)
		return ok && function.Recv == nil && function.Name.Name == name
	})
}

// failFirstSource is the repository under proof and the two commits compared.
type failFirstSource struct {
	root   string // top level of the user's worktree
	prefix string // declared path relative to root
	head   string
	base   string
}

func openFailFirstSource(ctx context.Context, repo, baseRef string) (failFirstSource, error) {
	var source failFirstSource
	root, err := failFirstGit(ctx, repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return source, NewValidationError(failFirstAction,
			fmt.Sprintf("Fail-first proof needs a Git worktree, and %s is not one: %v", repo, err),
			"Set Repo to the local worktree that holds the fix")
	}
	source.root = root
	if source.prefix, err = failFirstGit(ctx, repo, "rev-parse", "--show-prefix"); err != nil {
		return source, fmt.Errorf("fail-first proof: locate %s in its repository: %w", repo, err)
	}
	if !hasGoModule(source.root, source.prefix) {
		return source, NewValidationError(failFirstAction,
			fmt.Sprintf("Fail-first proof runs Go tests, and %s is not in a Go module", repo), failFirstFormat)
	}
	if err := requireCommittedGo(ctx, source.root); err != nil {
		return source, err
	}
	if source.head, err = failFirstGit(ctx, root, "rev-parse", "--verify", "HEAD^{commit}"); err != nil {
		return source, fmt.Errorf("fail-first proof: resolve HEAD: %w", err)
	}
	source.base, err = failFirstBase(ctx, root, baseRef, source.head)
	return source, err
}

// hasGoModule reports whether dir, or a parent of it inside root, has a go.mod.
func hasGoModule(root, prefix string) bool {
	for dir := filepath.Clean(prefix); ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(root, dir, "go.mod")); err == nil {
			return true
		}
		if dir == "." || dir == string(filepath.Separator) {
			return false
		}
	}
}

// requireCommittedGo rejects uncommitted Go changes: the proof is about the
// commit that will be delivered, not about what happens to be on disk.
func requireCommittedGo(ctx context.Context, root string) error {
	// Without optional locks, git status leaves the user's index as it is.
	output, err := failFirstGit(ctx, root, "--no-optional-locks", "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return fmt.Errorf("fail-first proof: git status: %w", err)
	}
	uncommitted := slices.DeleteFunc(uncommittedPaths(output), func(path string) bool {
		name := filepath.Base(path)
		return !strings.HasSuffix(name, ".go") && name != "go.mod" && name != "go.sum" && !isGoTestFile(path)
	})
	if len(uncommitted) > 0 {
		return NewValidationError(failFirstAction,
			fmt.Sprintf("Fail-first proof runs committed code, and %s has uncommitted Go changes: %s", root, strings.Join(uncommitted, ", ")),
			"Commit the fix and its test, then complete BUILD again")
	}
	return nil
}

// failFirstBase resolves the commit without the fix: the merge base of HEAD
// and ref, or of HEAD and origin's default branch when ref is empty.
func failFirstBase(ctx context.Context, root, ref, head string) (string, error) {
	refs := []string{ref}
	if ref == "" {
		refs = []string{"origin/HEAD", "origin/main", "origin/master"}
	}
	for _, candidate := range refs {
		commit, err := failFirstGit(ctx, root, "rev-parse", "--verify", "--quiet", "--end-of-options", candidate+"^{commit}")
		if err != nil {
			continue
		}
		base, err := failFirstGit(ctx, root, "merge-base", commit, head)
		if err != nil {
			return "", NewValidationError(failFirstAction,
				fmt.Sprintf("Fail-first proof found no common history between %s and HEAD: %v", candidate, err),
				"Fetch the missing history, or set Base to the commit just before the fix")
		}
		if base == head {
			return "", NewValidationError(failFirstAction,
				fmt.Sprintf("Fail-first proof has nothing to compare: %s already contains HEAD (%.12s), so the fix is on both sides", candidate, head),
				"Set Base to the commit just before the fix")
		}
		return base, nil
	}
	return "", NewValidationError(failFirstAction,
		fmt.Sprintf("Fail-first proof cannot find the base (tried %s)", strings.Join(refs, ", ")),
		"Set Base to a branch or commit without the fix")
}

func isGoTestFile(path string) bool {
	return strings.HasSuffix(path, "_test.go") || isTestdata(path)
}

func isTestdata(path string) bool { return slices.Contains(strings.Split(path, "/"), "testdata") }

type testOutcome int

const (
	testDidNotRun testOutcome = iota
	testPassed
	testFailed
	testPackageFailed // the test passed, then TestMain or a leak check failed
	testParentFailed  // the subtest passed inside a test that failed
	testSkipped
	testDidNotBuild
	testGaveUp // the go command itself ran out of time
)

type failFirstRun struct {
	outcome testOutcome
	output  string
	note    string // what was unusual about the run, for the reader
}

// run executes one test in the prepared copy and classifies what happened to
// that test, not what happened to the go command: a build failure is not a test
// failure. The error is for a proof that was stopped from outside.
func (p failFirstProver) run(parent context.Context, scratch failFirstScratch, prefix string, test failFirstTest, side string) (failFirstRun, error) {
	ctx, cancel := context.WithTimeout(parent, p.runTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-json", "-count=1",
		"-timeout="+p.testTimeout.String(), "-run="+exactTestPattern(test.name), test.pkg)
	cmd.Dir = filepath.Join(scratch.repo(), prefix)
	cmd.Env = scratch.testEnv()
	// A child that left the process group can hold the output pipe open.
	cmd.WaitDelay = failFirstWaitDelay
	stop := ownProcessGroup(cmd)
	finished := reportRunning(os.Stderr, fmt.Sprintf("%s %s", test, side), boundedexec.DefaultHeartbeat)
	log := &goTestLog{name: test.name, events: goTestEvents{own: map[string]bool{}}}
	cmd.Stdout, cmd.Stderr = log, log
	err := cmd.Run()
	finished()
	stop()
	if parent.Err() != nil {
		return failFirstRun{}, fmt.Errorf("fail-first proof stopped during %s: %w", test, parent.Err())
	}
	run := log.result()
	if ctx.Err() != nil {
		run.outcome = testGaveUp
	}
	if run.output == "" && err != nil {
		run.output = err.Error()
	}
	return run, nil
}

// reportRunning says that a test run has started, and that it is still going
// every interval until the returned function is called.
func reportRunning(w io.Writer, what string, interval time.Duration) (finished func()) {
	fmt.Fprintf(w, "▶  Fail-first proof: running %s\n", what)
	start, done := time.Now(), make(chan struct{})
	go func() {
		defer func() { _ = recover() }() //nolint:errcheck // a broken writer must not take the proof down
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				fmt.Fprintf(w, "⏳ Fail-first proof: %s still running (%s elapsed)\n", what, time.Since(start).Round(time.Second))
			}
		}
	}()
	return func() { close(done) }
}

// exactTestPattern matches one test and no test whose name merely contains it.
func exactTestPattern(name string) string {
	parts := strings.Split(name, "/")
	for i, part := range parts {
		parts[i] = "^" + regexp.QuoteMeta(part) + "$"
	}
	return strings.Join(parts, "/")
}

// goTestLog reads the output of go test -json as it arrives and keeps only what
// a verdict needs, because a test caught in a loop can print without end.
type goTestLog struct {
	name   string // the test in question
	events goTestEvents
	text   clippedText
	line   []byte // the last line, until it is complete
}

func (l *goTestLog) Write(output []byte) (int, error) {
	for part := range bytes.Lines(output) {
		// go test splits long lines itself, so an endless one is not from it.
		if len(l.line)+len(part) > maxFailFirstLine {
			l.text.add(l.line)
			l.line = l.line[:0]
		}
		if l.line = append(l.line, part...); l.line[len(l.line)-1] == '\n' {
			l.endLine()
		}
	}
	return len(output), nil
}

func (l *goTestLog) endLine() {
	var event struct {
		Action, Test, Output, FailedBuild string
	}
	err := json.Unmarshal(l.line, &event)
	if err != nil {
		l.text.add(l.line)
	}
	l.line = l.line[:0]
	if err != nil {
		return
	}
	l.text.add([]byte(event.Output))
	switch {
	case event.Action == "build-fail" || event.FailedBuild != "":
		l.events.buildFailed = true
	case event.Test == l.name:
		l.events.own[event.Action] = true
	case event.Action == "fail" && event.Test == "":
		l.events.packageFailed = true
	case event.Action == "fail":
		l.events.otherFailed = true
	}
}

// result is what the log came to, once the command has ended.
func (l *goTestLog) result() failFirstRun {
	if len(l.line) > 0 {
		l.endLine()
	}
	return failFirstRun{outcome: l.events.outcome(), output: l.text.String()}
}

// clippedText keeps the start and the end of a text. The start names a hung test
// and the end holds the last failure.
type clippedText struct {
	start, end []byte
	clipped    bool
}

func (c *clippedText) add(text []byte) {
	const half = maxFailFirstOutput / 2
	if len(c.start) == 0 {
		text = bytes.TrimLeft(text, " \t\r\n")
	}
	n := min(len(text), half-len(c.start))
	c.start = append(c.start, text[:n]...)
	c.end = append(c.end, text[n:]...)
	if extra := len(c.end) - half; extra > 0 {
		c.clipped = true
		c.end = append(c.end[:0], c.end[extra:]...)
	}
}

func (c *clippedText) String() string {
	middle := ""
	if c.clipped {
		middle = "\n…\n"
	}
	return strings.TrimSpace(strings.ToValidUTF8(string(c.start)+middle+string(c.end), ""))
}

// goTestEvents is what go test -json said about one test. Its own actions add
// up, because a package and its _test package can both declare the test.
type goTestEvents struct {
	own           map[string]bool
	buildFailed   bool
	packageFailed bool
	otherFailed   bool // for the -run pattern used here, a test around this one
}

func (e goTestEvents) outcome() testOutcome {
	switch {
	case e.buildFailed:
		return testDidNotBuild
	case e.own["fail"]:
		return testFailed
	case e.own["pass"] && e.otherFailed:
		return testParentFailed
	case e.own["pass"] && e.packageFailed:
		return testPackageFailed
	case e.own["pass"]:
		return testPassed
	case e.own["skip"]:
		return testSkipped
	case e.own["run"] && e.packageFailed:
		// A deadlock, os.Exit, or go test's own timeout ends the binary without
		// a verdict for the test that was running.
		return testFailed
	}
	return testDidNotRun
}

// verdict says what an unacceptable outcome means and how to fix it.
type verdict struct{ reason, fix string }

var headVerdicts = map[testOutcome]verdict{
	testFailed:        {"fails", "Fix the code or the test until it passes"},
	testPackageFailed: {"passes, but its package then fails", "Fix what TestMain or the leak check reports"},
	testParentFailed:  {"passes inside a test that fails", "Fix the code or the test until both pass"},
	testSkipped:       {"is skipped", "Name a test that runs in this environment"},
	testDidNotBuild:   {"does not build", "Commit everything the test needs, then try again. The proof runs a copy of this commit alone, so a go.work file, a replaced module, or a submodule outside it is missing"},
	testGaveUp:        {"did not finish in time", "Name a faster test that shows the same bug"},
	testDidNotRun:     {"did not run", "Check the package path and the exact test name"},
}

var baseVerdicts = map[testOutcome]verdict{
	testPassed:       {"also passes", "It does not show the bug. Change it until it fails for the reason the bug was reported. If the base already has the fix, set Base to the commit just before it"},
	testParentFailed: {"passes inside a test that fails", "Name the test that fails"},
	testSkipped:      {"is skipped", "Name a test that runs in this environment"},
	testDidNotBuild:  {"does not build", "That is not a failing test. Reach the bug through code that exists on both sides, in a test file that uses nothing the fix added, or waive the proof if that cannot be done"},
	testGaveUp:       {"did not finish in time", "Make the test bound its own wait, so that it fails instead of hanging"},
	testDidNotRun:    {"did not run", "Name a test that runs on both sides"},
}

func headError(test failFirstTest, source failFirstSource, run failFirstRun) error {
	v := headVerdicts[run.outcome]
	return NewValidationError(failFirstAction,
		fmt.Sprintf("Fail-first proof: %s %s on HEAD (%.12s)", test, v.reason, source.head), v.fix+":\n"+run.output)
}

func baseError(test failFirstTest, source failFirstSource, run failFirstRun) error {
	v := baseVerdicts[run.outcome]
	return NewValidationError(failFirstAction,
		fmt.Sprintf("Fail-first proof: %s %s without the fix (%.12s with HEAD's test files)", test, v.reason, source.base), v.fix+":\n"+run.output)
}
