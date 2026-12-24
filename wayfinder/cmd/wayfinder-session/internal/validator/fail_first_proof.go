package validator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	failFirstTestTimeout = 5 * time.Minute  // go test's own limit, after which the test binary ends itself
	failFirstRunTimeout  = 10 * time.Minute // limit on one go test command, compilation included
	failFirstGitTimeout  = 2 * time.Minute
	failFirstWaitDelay   = 5 * time.Second
	maxFailFirstOutput   = 4000 // bytes of output quoted in an error
)

// failFirstProver runs tests against committed code in a throwaway clone, so
// the user's worktree, index, and worktree list are never touched.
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
	scratch, err := os.MkdirTemp("", "wayfinder-fail-first-")
	if err != nil {
		return fmt.Errorf("fail-first proof: create scratch directory: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(scratch); err != nil {
			fmt.Fprintf(os.Stderr, "⚠️  Could not remove %s: %v\n", scratch, err)
		}
	}()
	clone := filepath.Join(scratch, "repo")
	if _, err := failFirstGit(ctx, scratch, "clone", "--quiet", "--shared", "--no-checkout", "--", source.root, clone); err != nil {
		return fmt.Errorf("fail-first proof: copy repository: %w", err)
	}
	dir := filepath.Join(clone, source.prefix)
	declaredIn := make(map[failFirstTest][]string, len(tests))

	// HEAD goes first: a misspelled or broken test is clearer to report there
	// than as a missing failure on the base.
	if err := checkoutFailFirst(ctx, clone, source.head); err != nil {
		return err
	}
	for _, test := range tests {
		run := p.run(ctx, dir, test)
		if run.outcome != testPassed {
			return headError(test, source, run)
		}
		declaredIn[test] = filesDeclaring(clone, source.prefix, test)
	}
	for _, test := range tests {
		run, err := p.runOnBase(ctx, clone, source, test, declaredIn[test])
		if err != nil {
			return err
		}
		if run.outcome != testFailed {
			return baseError(test, source, run)
		}
		fmt.Fprintf(os.Stderr, "✓ Fail-first proof: %s fails on %.12s and passes on %.12s\n", test, source.base, source.head)
	}
	return nil
}

// runOnBase runs test on the base with HEAD's test files. In Go one test file
// that uses something the fix added stops its whole package from building, and
// fixes usually bring such tests along. If that happens, the test gets a second
// chance with only the file that declares it.
func (p failFirstProver) runOnBase(ctx context.Context, clone string, source failFirstSource, test failFirstTest, declaredIn []string) (failFirstRun, error) {
	onlyThisTest := func(path string) bool { return isTestdata(path) || slices.Contains(declaredIn, path) }
	var run failFirstRun
	for _, wanted := range []func(string) bool{isGoTestFile, onlyThisTest} {
		if err := checkoutFailFirst(ctx, clone, source.base); err != nil {
			return run, err
		}
		if err := overlayTestFiles(ctx, clone, source, wanted); err != nil {
			return run, err
		}
		run = p.run(ctx, filepath.Join(clone, source.prefix), test)
		if run.outcome != testDidNotBuild {
			break
		}
	}
	return run, nil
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
	if err := requireCommittedGo(source.root); err != nil {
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
func requireCommittedGo(root string) error {
	uncommitted, err := getUncommittedFilesInProjectDir(root)
	if err != nil {
		return fmt.Errorf("fail-first proof: %w", err)
	}
	uncommitted = slices.DeleteFunc(uncommitted, func(path string) bool {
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

func checkoutFailFirst(ctx context.Context, clone, commit string) error {
	// The previous run may have left files behind; both sides start clean.
	if _, err := failFirstGit(ctx, clone, "clean", "-ffdxq"); err != nil {
		return fmt.Errorf("fail-first proof: clean scratch copy: %w", err)
	}
	if _, err := failFirstGit(ctx, clone, "checkout", "--quiet", "--force", "--detach", commit); err != nil {
		return fmt.Errorf("fail-first proof: check out %.12s: %w", commit, err)
	}
	return nil
}

// overlayTestFiles gives the base checkout HEAD's version of every wanted file
// that changed since the base, including removals: a helper that moved between
// test files would otherwise be declared twice.
func overlayTestFiles(ctx context.Context, clone string, source failFirstSource, wanted func(string) bool) error {
	changed, err := failFirstGit(ctx, clone, "diff", "--name-status", "--no-renames", "-z", source.base, source.head)
	if err != nil {
		return fmt.Errorf("fail-first proof: list changed files: %w", err)
	}
	fields := strings.Split(changed, "\x00")
	var overlay []string
	for i := 0; i+1 < len(fields); i += 2 {
		path := fields[i+1]
		if !wanted(path) {
			continue
		}
		if fields[i] != "D" {
			overlay = append(overlay, path)
			continue
		}
		if err := os.Remove(filepath.Join(clone, filepath.FromSlash(path))); err != nil {
			return fmt.Errorf("fail-first proof: remove %s from the base: %w", path, err)
		}
	}
	for chunk := range slices.Chunk(overlay, 200) {
		args := append([]string{"--literal-pathspecs", "checkout", "--quiet", source.head, "--"}, chunk...)
		if _, err := failFirstGit(ctx, clone, args...); err != nil {
			return fmt.Errorf("fail-first proof: copy test files onto the base: %w", err)
		}
	}
	return nil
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
	testSkipped
	testDidNotBuild
	testGaveUp // the go command itself ran out of time
)

type failFirstRun struct {
	outcome testOutcome
	output  string
}

// run executes one test and classifies what happened to that test, not what
// happened to the go command: a build failure is not a test failure.
func (p failFirstProver) run(parent context.Context, dir string, test failFirstTest) failFirstRun {
	ctx, cancel := context.WithTimeout(parent, p.runTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-json", "-count=1",
		"-timeout="+p.testTimeout.String(), "-run="+exactTestPattern(test.name), test.pkg)
	cmd.Dir = dir
	cmd.Env = failFirstEnv()
	// A child of the test can hold the output pipe open after go is killed.
	cmd.WaitDelay = failFirstWaitDelay
	output, err := cmd.CombinedOutput()
	run := classifyGoTest(output, test.name)
	if ctx.Err() != nil {
		run.outcome = testGaveUp
	}
	if run.output == "" && err != nil {
		run.output = err.Error()
	}
	if excess := len(run.output) - maxFailFirstOutput; excess > 0 {
		run.output = "…" + strings.ToValidUTF8(run.output[excess:], "")
	}
	return run
}

// exactTestPattern matches one test and no test whose name merely contains it.
func exactTestPattern(name string) string {
	parts := strings.Split(name, "/")
	for i, part := range parts {
		parts[i] = "^" + regexp.QuoteMeta(part) + "$"
	}
	return strings.Join(parts, "/")
}

func classifyGoTest(output []byte, name string) failFirstRun {
	var run failFirstRun
	var text strings.Builder
	started, packageFailed := false, false
	for line := range bytes.Lines(output) {
		var event struct {
			Action, Test, Output, FailedBuild string
		}
		if json.Unmarshal(line, &event) != nil {
			text.Write(line)
			continue
		}
		text.WriteString(event.Output)
		switch {
		case event.Action == "build-fail" || event.FailedBuild != "":
			run.outcome = testDidNotBuild
		case event.Test == "" && event.Action == "fail":
			packageFailed = true
		case event.Test != name:
		case event.Action == "run":
			started = true
		case event.Action == "pass":
			run.outcome = testPassed
		case event.Action == "fail":
			run.outcome = testFailed
		case event.Action == "skip":
			run.outcome = testSkipped
		}
	}
	// A deadlock, os.Exit, or go test's own timeout ends the binary without a
	// verdict for the test that was running.
	if run.outcome == testDidNotRun && started && packageFailed {
		run.outcome = testFailed
	}
	run.output = strings.TrimSpace(text.String())
	return run
}

// verdict says what an unacceptable outcome means and how to fix it.
type verdict struct{ reason, fix string }

var headVerdicts = map[testOutcome]verdict{
	testFailed:      {"fails", "Fix the code or the test until it passes"},
	testSkipped:     {"is skipped", "Name a test that runs in this environment"},
	testDidNotBuild: {"does not build", "Commit everything the test needs, then try again"},
	testGaveUp:      {"did not finish in time", "Name a faster test that shows the same bug"},
	testDidNotRun:   {"did not run", "Check the package path and the exact test name"},
}

var baseVerdicts = map[testOutcome]verdict{
	testPassed:      {"also passes", "It does not show the bug. Change it until it fails for the reason the bug was reported"},
	testSkipped:     {"is skipped", "Name a test that runs in this environment"},
	testDidNotBuild: {"does not build", "That is not a failing test. Reach the bug through code that exists on both sides, in a test file that uses nothing the fix added, or waive the proof if that cannot be done"},
	testGaveUp:      {"did not finish in time", "Make the test bound its own wait, so that it fails instead of hanging"},
	testDidNotRun:   {"did not run", "Name a test that runs on both sides"},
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

// failFirstGit runs git in dir and returns its trimmed standard output. Hooks
// are off so that a global hooks path cannot act on the scratch clone.
func failFirstGit(parent context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, failFirstGitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)...)
	cmd.Dir = dir
	cmd.Env = failFirstEnv()
	cmd.WaitDelay = failFirstWaitDelay
	output, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return "", fmt.Errorf("%w: %s", err, bytes.TrimSpace(exit.Stderr))
		}
		return "", err
	}
	return strings.TrimSuffix(string(output), "\n"), nil
}

// failFirstEnv drops the variables that make git ignore the directory it runs
// in. A hook exports them, and with them set a checkout meant for the scratch
// clone would rewrite the user's worktree.
func failFirstEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_PREFIX",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE":
			return true
		}
		return false
	})
}
