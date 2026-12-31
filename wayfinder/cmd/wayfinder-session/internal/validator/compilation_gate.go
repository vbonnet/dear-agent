package validator

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/boundedexec"
)

// CompilationResult holds the result of a compilation attempt
type CompilationResult struct {
	Success         bool
	Output          string
	ExitCode        int
	ErrorMessage    string
	TestCount       int
	FailureCount    int
	SkipCount       int     // Number of skipped/ignored tests
	CoveragePercent float64 // Test coverage percentage (0.0 if not available)
	// Skipped is true when no command ran; SkipReason says why. A skipped
	// result still reports Success so the gate does not block, but it must
	// be recorded as a skip, not a pass.
	Skipped    bool
	SkipReason string
}

// validateCompilation runs language-specific build and test commands
// Returns ValidationError if code doesn't compile or tests fail
func validateCompilation(projectDir, phaseName string, ledger *GateLedger) error {
	// Only validate compilation for BUILD (Implementation) phase
	if phaseName != "BUILD" {
		return nil
	}

	// Detect project language
	lang, err := detectProjectLanguage(projectDir)
	if err != nil {
		// If we can't detect language, skip compilation validation
		// (allows for non-code projects like documentation)
		ledger.skip(GateBuild, "no recognized project language")
		ledger.skip(GateTests, "no recognized project language")
		return nil //nolint:nilerr // intentional: the skip is recorded in the ledger
	}

	if err := ledger.run(GateBuild, func() error {
		return validateBuild(projectDir, lang, ledger)
	}); err != nil {
		return err
	}
	return ledger.run(GateTests, func() error {
		return validateTests(projectDir, lang, ledger)
	})
}

// validateBuild runs the project's build command and records the outcome.
func validateBuild(projectDir, lang string, ledger *GateLedger) error {
	buildResult := runBuild(projectDir, lang)

	if !buildResult.Success {
		return NewValidationError(
			"complete BUILD",
			fmt.Sprintf("build failed with %d compilation errors", buildResult.ExitCode),
			fmt.Sprintf("Fix compilation errors:\n%s\n\nThen re-run: wayfinder session complete-phase BUILD", buildResult.Output),
		)
	}

	if buildResult.Skipped {
		ledger.skip(GateBuild, buildResult.SkipReason)
	} else {
		ledger.pass(GateBuild, "")
	}
	return nil
}

// validateTests runs the project's test command and records the outcome.
func validateTests(projectDir, lang string, ledger *GateLedger) error {
	testResult, err := runTests(projectDir, lang)
	if err != nil {
		return NewValidationError(
			"complete BUILD",
			fmt.Sprintf("failed to run test command: %v", err),
			"Check test framework installation and try again",
		)
	}

	if !testResult.Success {
		return NewValidationError(
			"complete BUILD",
			fmt.Sprintf("tests failed with %d failures", testResult.FailureCount),
			fmt.Sprintf("Fix failing tests:\n%s\n\nThen re-run: wayfinder session complete-phase BUILD", testResult.Output),
		)
	}

	if testResult.Skipped {
		ledger.skip(GateTests, testResult.SkipReason)
		return nil
	}

	// Verify test count > 0
	if testResult.TestCount == 0 {
		return NewValidationError(
			"complete BUILD",
			"no tests found (test count = 0)",
			"Add at least 1 test before completing BUILD. For new features, aim for ≥3 tests (happy path + error cases + edge cases).",
		)
	}

	// Warn if test count < 3 for new features (non-blocking)
	if testResult.TestCount < 3 {
		fmt.Fprintf(os.Stderr, "⚠️  Warning: Only %d test(s) found. For new features, aim for ≥3 tests.\n", testResult.TestCount)
	}

	ledger.pass(GateTests, "")
	return nil
}

// detectProjectLanguage detects the primary language of the project
func detectProjectLanguage(projectDir string) (string, error) {
	// Check for language-specific marker files in order of preference
	checks := []struct {
		file string
		lang string
	}{
		{"go.mod", "go"},
		{"go.sum", "go"},
		{"package.json", "javascript"},
		{"tsconfig.json", "typescript"},
		{"requirements.txt", "python"},
		{"setup.py", "python"},
		{"Cargo.toml", "rust"},
		{"pom.xml", "java"},
		{"build.gradle", "java"},
	}

	for _, check := range checks {
		path := filepath.Join(projectDir, check.file)
		if _, err := os.Stat(path); err == nil {
			return check.lang, nil
		}
	}

	// Fallback: check for source files
	entries, err := os.ReadDir(projectDir)
	if err != nil {
		return "", err
	}

	langCounts := make(map[string]int)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		ext := filepath.Ext(entry.Name())
		switch ext {
		case ".go":
			langCounts["go"]++
		case ".py":
			langCounts["python"]++
		case ".ts":
			langCounts["typescript"]++
		case ".js":
			langCounts["javascript"]++
		case ".rs":
			langCounts["rust"]++
		case ".java":
			langCounts["java"]++
		}
	}

	// Return language with most files
	maxCount := 0
	detectedLang := ""
	for lang, count := range langCounts {
		if count > maxCount {
			maxCount = count
			detectedLang = lang
		}
	}

	if detectedLang == "" {
		return "", fmt.Errorf("no recognized language found in %s", projectDir)
	}

	return detectedLang, nil
}

// compilationBuildTimeout and compilationTestTimeout bound the BUILD gate's
// shell-outs. The build previously had no bound at all.
const (
	compilationBuildTimeout = 5 * time.Minute
	compilationTestTimeout  = 5 * time.Minute
)

// runBuild executes the build command for the detected language
func runBuild(projectDir, lang string) *CompilationResult {
	cmd := boundedexec.Command{
		Dir:     projectDir,
		Label:   "BUILD compilation",
		Timeout: compilationBuildTimeout,
	}

	switch lang {
	case "go":
		cmd.Name, cmd.Args = "go", []string{"build", "./..."}
	case "python":
		// Python syntax check over every module inside the project, so a
		// src/ layout with no top-level modules is still compiled.
		pyFiles, err := pythonSources(projectDir)
		if err != nil {
			// The message goes in Output as well: that is the field the
			// caller renders, so a diagnostic that lives only in ErrorMessage
			// reaches the operator as "0 compilation errors" and no remedy.
			diagnostic := fmt.Sprintf("cannot enumerate Python sources in %s: %v", projectDir, err)
			return &CompilationResult{
				Success:      false,
				Output:       diagnostic,
				ErrorMessage: diagnostic,
			}
		}
		if len(pyFiles) == 0 {
			return &CompilationResult{Success: true, Skipped: true, SkipReason: "no Python sources"}
		}
		// Anchor each relative name to the project directory, so a module named
		// like an option, such as -worker.py, is read as a filename. "--"
		// would do the same only on Pythons whose py_compile uses argparse.
		args := []string{"-m", "py_compile"}
		for _, f := range pyFiles {
			if !filepath.IsAbs(f) {
				f = "." + string(filepath.Separator) + f
			}
			args = append(args, f)
		}
		cmd.Name, cmd.Args = "python", args
	case "javascript", "typescript":
		// Check if package.json has build script
		if _, err := os.Stat(filepath.Join(projectDir, "package.json")); err != nil {
			// No build script, skip build validation
			return &CompilationResult{Success: true, Skipped: true, SkipReason: "no package.json build script"}
		}
		cmd.Name, cmd.Args = "npm", []string{"run", "build"}
	case "rust":
		cmd.Name, cmd.Args = "cargo", []string{"build"}
	case "java":
		// Try Maven first, then Gradle
		switch {
		case fileExists(filepath.Join(projectDir, "pom.xml")):
			cmd.Name, cmd.Args = "mvn", []string{"compile"}
		case fileExists(filepath.Join(projectDir, "build.gradle")):
			cmd.Name, cmd.Args = "gradle", []string{"build"}
		default:
			return &CompilationResult{Success: true, Skipped: true, SkipReason: "no build file for " + lang}
		}
	default:
		// Unknown language, skip build validation
		return &CompilationResult{Success: true, Skipped: true, SkipReason: "no build command for " + lang}
	}

	res := cmd.Run()
	return &CompilationResult{
		Success:      res.Err == nil,
		Output:       compilationOutput(res),
		ExitCode:     res.ExitCode(),
		ErrorMessage: "",
	}
}

// runTests executes the test command for the detected language
func runTests(projectDir, lang string) (*CompilationResult, error) {
	cmd := boundedexec.Command{
		Dir:     projectDir,
		Label:   "BUILD tests",
		Timeout: compilationTestTimeout,
	}

	switch lang {
	case "go":
		cmd.Name, cmd.Args = "go", []string{"test", "./...", "-v"}
	case "python":
		// Try pytest first, fall back to unittest
		if _, err := exec.LookPath("pytest"); err == nil {
			cmd.Name, cmd.Args = "pytest", []string{"-v"}
		} else {
			cmd.Name, cmd.Args = "python", []string{"-m", "unittest", "discover", "-v"}
		}
	case "javascript", "typescript":
		cmd.Name, cmd.Args = "npm", []string{"test"}
	case "rust":
		cmd.Name, cmd.Args = "cargo", []string{"test"}
	case "java":
		// Try Maven first, then Gradle
		switch {
		case fileExists(filepath.Join(projectDir, "pom.xml")):
			cmd.Name, cmd.Args = "mvn", []string{"test"}
		case fileExists(filepath.Join(projectDir, "build.gradle")):
			cmd.Name, cmd.Args = "gradle", []string{"test"}
		default:
			return &CompilationResult{Success: true, Skipped: true, SkipReason: "no build file for " + lang}, nil
		}
	default:
		// Unknown language, skip test validation
		return &CompilationResult{Success: true, Skipped: true, SkipReason: "no test command for " + lang}, nil
	}

	res := cmd.Run()
	output := compilationOutput(res)

	// Parse test results
	testCount, failureCount := parseTestOutput(output, lang)

	return &CompilationResult{
		Success:      res.Err == nil && failureCount == 0,
		Output:       output,
		ExitCode:     res.ExitCode(),
		TestCount:    testCount,
		FailureCount: failureCount,
	}, nil
}

// fileExists reports whether path is present, without distinguishing why not.
func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// compilationOutput annotates a timed-out run so the operator sees the bound
// rather than a silently truncated log.
func compilationOutput(res boundedexec.Result) string {
	if res.TimedOut {
		return res.Output + fmt.Sprintf("\n[timed out after %s]\n", res.Elapsed.Round(time.Second))
	}
	return res.Output
}

// parseTestOutput parses test output to extract test count and failure count
func parseTestOutput(output, lang string) (testCount, failureCount int) {
	lines := strings.Split(output, "\n")

	switch lang {
	case "go":
		return parseGoTestOutput(lines)
	case "python":
		return parsePythonTestOutput(lines)
	case "javascript", "typescript":
		return parseJSTestOutput(lines)
	case "rust":
		return parseRustTestOutput(lines)
	case "java":
		return parseJavaTestOutput(lines)
	}

	return 0, 0
}

// parseGoTestOutput parses Go test output
// Looks for "--- PASS: TestName" and "--- FAIL: TestName"
func parseGoTestOutput(lines []string) (testCount, failureCount int) {
	for _, line := range lines {
		if strings.HasPrefix(line, "--- PASS:") {
			testCount++
		} else if strings.HasPrefix(line, "--- FAIL:") {
			testCount++
			failureCount++
		}
	}
	return testCount, failureCount
}

// parsePythonTestOutput parses pytest or unittest output
// pytest: "test_file.py::test_name PASSED"
// unittest: "test_name (module.TestClass) ... ok"
func parsePythonTestOutput(lines []string) (testCount, failureCount int) {
	for _, line := range lines {
		if strings.Contains(line, "PASSED") || strings.Contains(line, "... ok") {
			testCount++
		} else if strings.Contains(line, "FAILED") || strings.Contains(line, "... FAIL") {
			testCount++
			failureCount++
		}
	}
	return testCount, failureCount
}

// vitestStatus is what Vitest's summary lines can say of a number of tests.
const vitestStatus = `(?:failed|passed|expected fail|skipped|todo)`

// JavaScript runners' own summary lines. Each states a run's totals, so when a
// package printed one it is the whole answer for that package, and a test's own
// log line, such as a console.log of "FAILOVER" or "AUTH_FAILED", never reaches
// the count. They also sit at the end of the log, which bounded output always
// keeps.
var (
	// Colour codes, with the forms terminfo gives the reset: "\x1b[0m" and, as
	// cargo's test harness prints it, "\x1b(B\x1b[m".
	ansiEscape = regexp.MustCompile(`\x1b(?:\[[0-9;]*m|\(B)|\x0f`)
	// What a monorepo runner puts before each line of a package's own output:
	// "web:test: " from Turborepo, "packages/web test: " from pnpm -r. It names
	// the test script, so a test's own log line rarely looks like one.
	workspacePrefix = regexp.MustCompile(`^\S+[: ]test[\w:-]*: ?`)
	// The line npm prints before it runs a package's script, which is all that
	// separates one package from the next under npm workspaces:
	// "> demo@1.0.0 test", or "> demo@ test" for a package without a version.
	// The group is the script's name.
	npmScriptHeader = regexp.MustCompile(`^> (?:@[^\s@/]+/)?[^\s@/]+@(?:\d+\.\d+\.\d+\S*)? (\S+)`)
	// The scripts whose per-test status marks are read as tests: "test",
	// "test:unit", "test-e2e". A "lint" or "build" script prints marks too.
	npmTestScript = regexp.MustCompile(`^test(?:$|[:-])`)
	// The summary patterns below match the whole line, so that a log line that
	// only starts like one, such as "Tests: 3 passed validation", is not read.
	//
	// Jest: "Tests:       1 failed, 1 skipped, 2 passed, 4 total".
	// Vitest: "      Tests  1 failed | 3 passed (4)" and "      Tests  no tests".
	jsTestsSummary = regexp.MustCompile(`^\s*Tests(?::\s+(?:\d+ (?:failed|skipped|todo|passed), )*\d+ total|` +
		`\s+(?:no tests|\d+ ` + vitestStatus + `(?: \| \d+ ` + vitestStatus + `)* \(\d+\)))\s*$`)
	jsPassedCount = regexp.MustCompile(`(\d+) passed`)
	jsFailedCount = regexp.MustCompile(`(\d+) failed`)
	// A test file that fails to load runs no tests, so only these lines show it.
	// Jest: "Test Suites: 1 failed, 2 total", or "1 failed, 1 of 2 total" when it
	// stopped early. Vitest: " Test Files  1 failed | 1 passed (2)".
	jsFailedSuites = regexp.MustCompile(`^\s*Test (?:Suites:|Files)\s+(\d+) failed` +
		`(?:(?:, \d+ (?:skipped|passed|total|of \d+ total))+|(?: \| \d+ ` + vitestStatus + `)* \(\d+\))\s*$`)
	// Mocha: "  2 passing (8ms)" and "  1 failing".
	mochaSummary = regexp.MustCompile(`^\s*(\d+) (passing|failing)(?: \([^)]*\))?\s*$`)
	// node:test: "ℹ pass 2" from the spec reporter, "# pass 2" from TAP. A
	// cancelled test did not finish, and node exits non-zero for it.
	nodeTestSummary = regexp.MustCompile(`^(?:ℹ|#) (pass|fail|cancelled) (\d+)$`)
	// Per-test status marks, used only when no summary was printed.
	jsPassMark = regexp.MustCompile(`^\s*[✓✔√] `)
	jsFailMark = regexp.MustCompile(`^\s*[✕✗✖×] `)
)

// jsTally counts one package's test results, from its runner's summary and,
// separately, from its per-test status marks.
type jsTally struct {
	// otherScript is set when the output is from an npm script that isn't named
	// for tests, such as "lint" or "pretest". Its status marks are not counted,
	// but a test runner's summary is.
	otherScript              bool
	summary                  bool
	tests, failures          int
	marksPassed, marksFailed int
	// suitesFailed is the failed suites of the run whose summary is being read:
	// Jest and Vitest print it just before that run's "Tests" line.
	suitesFailed int
	// lostSuites is the failed suites of runs that ended before their "Tests"
	// line, which a later run's totals do not cover.
	lostSuites int
}

// add counts one line of the package's output, without its workspace prefix.
func (t *jsTally) add(line string) {
	switch {
	case jsFailedSuites.MatchString(line):
		t.lostSuites += t.suitesFailed
		t.suitesFailed = firstCount(jsFailedSuites, line)
	case jsTestsSummary.MatchString(line):
		t.addSummary(firstCount(jsPassedCount, line), firstCount(jsFailedCount, line))
	case mochaSummary.MatchString(line):
		m := mochaSummary.FindStringSubmatch(line)
		if m[2] == "passing" {
			t.addSummary(parseCount(m[1]), 0)
		} else {
			t.addSummary(0, parseCount(m[1]))
		}
	case nodeTestSummary.MatchString(line):
		m := nodeTestSummary.FindStringSubmatch(line)
		if m[1] == "pass" {
			t.addSummary(parseCount(m[2]), 0)
		} else {
			t.addSummary(0, parseCount(m[2]))
		}
	case jsPassMark.MatchString(line):
		t.marksPassed++
	case jsFailMark.MatchString(line):
		t.marksFailed++
	}
}

// addSummary adds the totals of one run. A failed suite is at least one failure
// even when none of its tests ran, but it adds no test.
func (t *jsTally) addSummary(passed, failed int) {
	t.summary = true
	t.tests += passed + failed
	t.failures += max(failed, t.suitesFailed)
	t.suitesFailed = 0
}

// counts returns the tests the package ran and its failures.
func (t *jsTally) counts() (tests, failures int) {
	suites := t.lostSuites + t.suitesFailed
	switch {
	case t.summary:
		return t.tests, t.failures + suites
	case t.otherScript:
		return 0, suites
	default:
		return t.marksPassed + t.marksFailed, max(t.marksFailed, suites)
	}
}

// parseJSTestOutput parses Jest, Vitest, Mocha and node:test output. It reads
// each package's summary lines, and falls back to per-test status marks at the
// start of a line for a package that printed none, such as one that crashed
// while the others in the monorepo finished. The packages are then summed.
func parseJSTestOutput(lines []string) (testCount, failureCount int) {
	// The current tally of each prefix; runners interleave their packages.
	current := map[string]*jsTally{}
	var tallies []*jsTally
	for _, raw := range lines {
		line := strings.TrimRight(ansiEscape.ReplaceAllString(raw, ""), "\r")
		prefix := workspacePrefix.FindString(line)
		line = line[len(prefix):]
		tally := current[prefix]
		script := npmScriptHeader.FindStringSubmatch(line)
		if tally == nil || script != nil {
			tally = &jsTally{otherScript: script != nil && !npmTestScript.MatchString(script[1])}
			current[prefix] = tally
			tallies = append(tallies, tally)
		}
		tally.add(line)
	}
	for _, t := range tallies {
		tests, failures := t.counts()
		testCount += tests
		failureCount += failures
	}
	return testCount, failureCount
}

// rustTestResult matches the line cargo prints after each test binary: the
// unit tests, every integration test file and the Doc-tests each get one.
var rustTestResult = regexp.MustCompile(`^\s*test result: (?:ok|FAILED)\. (\d+) passed; (\d+) failed;`)

// parseRustTestOutput parses Cargo test output, summing passed and failed
// tests across every "test result:" line. Ignored tests are not counted. The
// harness colours "ok" and "FAILED" when CARGO_TERM_COLOR is "always", so colour
// codes are stripped first.
func parseRustTestOutput(lines []string) (testCount, failureCount int) {
	for _, line := range lines {
		m := rustTestResult.FindStringSubmatch(ansiEscape.ReplaceAllString(line, ""))
		if m == nil {
			continue
		}
		passed, failed := parseCount(m[1]), parseCount(m[2])
		testCount += passed + failed
		failureCount += failed
	}
	return testCount, failureCount
}

// logTime matches the time that a logger can put at the start of Maven's lines.
const logTime = `^[-\d:.,TZ ]*`

// mavenTestsRun matches a Surefire count line, with the "[INFO] " or "[ERROR] "
// that Maven 3 puts before it and the time a logger can add before that. JUnit's
// own text runner prints only the first two counts: "Tests run: 3,  Failures: 1".
// The whole line has to match, so that a count a test quotes in its own output,
// such as an expected message, is not read as a result.
var mavenTestsRun = regexp.MustCompile(logTime + `(?:\[(?:INFO|WARNING|ERROR)\] +)?` +
	`Tests run: (\d+),\s+Failures: (\d+)(?:, Errors: (\d+)(?:, Skipped: (\d+))?(?:, Flakes: \d+)?)?` +
	`(,? Time elapsed: .*)?\s*$`)

// mavenModuleHeader matches the line that opens each module of a reactor build:
// "[INFO] Building api 1.0 [2/2]".
var mavenModuleHeader = regexp.MustCompile(logTime + `\[INFO\] +Building .+ \[\d+/\d+\]\s*$`)

// javaCounts is a number of tests run and how many of them failed.
type javaCounts struct{ tests, failures int }

func (c *javaCounts) add(o javaCounts) {
	c.tests += o.tests
	c.failures += o.failures
}

// parseJavaTestOutput parses Maven Surefire output. Surefire prints a count
// line per test class, with "Time elapsed", and then, under "Results:", a total
// for the module without it. The total replaces the class lines before it, so
// classes are not counted twice; the class lines of a module that ended before
// its total, because its test process crashed, are counted themselves. Modules
// are summed. Errors count as failures, and skipped tests are not counted as
// run.
//
// JUnit's own two-field totals have no "Errors" count. They are summed, and
// count only when no Surefire line follows them, since a test that runs JUnit
// itself prints one in the middle of Surefire's output. Beside class lines the
// larger of the two counts holds, so neither can hide the other's failures.
func parseJavaTestOutput(lines []string) (testCount, failureCount int) {
	var total, classes, junit javaCounts
	closeModule := func() {
		total.add(javaCounts{
			tests:    max(classes.tests, junit.tests),
			failures: max(classes.failures, junit.failures),
		})
		classes, junit = javaCounts{}, javaCounts{}
	}
	for _, raw := range lines {
		line := ansiEscape.ReplaceAllString(raw, "")
		if mavenModuleHeader.MatchString(line) {
			closeModule()
			continue
		}
		m := mavenTestsRun.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		counts := javaCounts{
			// A class skipped as a whole can read "Tests run: 0, ... Skipped: 1".
			tests:    max(0, parseCount(m[1])-parseCount(m[4])),
			failures: parseCount(m[2]) + parseCount(m[3]),
		}
		if m[3] == "" {
			junit.add(counts)
			continue
		}
		junit = javaCounts{}
		if m[5] != "" {
			classes.add(counts)
			continue
		}
		classes = javaCounts{}
		total.add(counts)
	}
	closeModule()
	return total.tests, total.failures
}

// firstCount returns the number captured by re's first group in line, or 0.
func firstCount(re *regexp.Regexp, line string) int {
	if m := re.FindStringSubmatch(line); m != nil {
		return parseCount(m[1])
	}
	return 0
}

// parseCount converts a regexp-matched run of digits; an empty group reads as 0.
func parseCount(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}
