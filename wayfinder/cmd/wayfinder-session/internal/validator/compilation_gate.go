package validator

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

// validateCompilation runs language-specific build and test commands in each
// of the target's build directories. Returns ValidationError if code doesn't
// compile or tests fail in any of them. A gate passes when it ran in at least
// one directory, and is skipped when it ran in none; with more than one
// directory, or one other than the repository, its stamp names each
// directory, why the gate did not run there, and how many tests ran there, so
// a directory with no tests is not hidden behind a sibling's pass.
func validateCompilation(code codeTarget, phaseName string, ledger *GateLedger) error {
	// Only validate compilation for BUILD (Implementation) phase
	if phaseName != "BUILD" {
		return nil
	}
	var builds, tests dirNotes
	testCount := 0
	for _, dir := range code.builds {
		result, err := compileIn(dir)
		if err != nil {
			return err
		}
		builds.add(dir, result.buildSkip, "")
		tests.add(dir, result.testSkip, countTests(result.testCount))
		testCount += result.testCount
	}
	single := code.note() == ""
	if builds.ran {
		ledger.pass(GateBuild, builds.note(single))
	} else {
		ledger.skip(GateBuild, builds.skipNote(single))
	}
	if !tests.ran {
		ledger.skip(GateTests, tests.skipNote(single))
		return nil
	}

	// Verify test count > 0
	if testCount == 0 {
		return NewValidationError(
			"complete BUILD",
			"no tests found (test count = 0)",
			"Add at least 1 test before completing BUILD. For new features, aim for ≥3 tests (happy path + error cases + edge cases).",
		)
	}

	// Warn if test count < 3 for new features (non-blocking)
	if testCount < 3 {
		fmt.Fprintf(os.Stderr, "⚠️  Warning: Only %d test(s) found. For new features, aim for ≥3 tests.\n", testCount)
	}

	ledger.pass(GateTests, tests.note(single))
	return nil
}

// dirNotes collects one gate's outcome in each build directory for its stamp.
type dirNotes struct {
	entries     []string
	firstReason string // the first directory's skip reason
	ran         bool   // the gate ran in at least one directory
}

// add records that the gate ran in dir, with detail such as a test count, or
// was skipped there for reason.
func (n *dirNotes) add(dir, reason, detail string) {
	switch {
	case reason != "":
		if n.firstReason == "" {
			n.firstReason = reason
		}
		n.entries = append(n.entries, dir+" skipped: "+reason)
	case detail != "":
		n.ran = true
		n.entries = append(n.entries, dir+": "+detail)
	default:
		n.ran = true
		n.entries = append(n.entries, dir)
	}
}

// note is the stamp note for a gate that ran: none when it ran in the
// repository alone, else every directory's outcome.
func (n dirNotes) note(single bool) string {
	if single {
		return ""
	}
	return strings.Join(n.entries, "; ")
}

// skipNote is the stamp reason for a gate that ran nowhere.
func (n dirNotes) skipNote(single bool) string {
	if single {
		return n.firstReason
	}
	return strings.Join(n.entries, "; ")
}

// countTests says how many tests ran, for a stamp.
func countTests(n int) string {
	if n == 1 {
		return "1 test"
	}
	return fmt.Sprintf("%d tests", n)
}

// compiled is what building and testing one directory found: why the build
// or the tests did not run there, if they did not, and how many tests ran.
type compiled struct {
	buildSkip, testSkip string
	testCount           int
}

// compileIn builds and tests one directory with its project's toolchain.
func compileIn(projectDir string) (compiled, error) {
	// Detect project language
	lang, err := detectProjectLanguage(projectDir)
	if err != nil {
		// If we can't detect language, skip compilation validation
		// (allows for non-code projects like documentation)
		return compiled{buildSkip: "no recognized project language", testSkip: "no recognized project language"}, nil //nolint:nilerr // intentional: the caller records the skip
	}

	if lang == "go" {
		if reason := goWithoutModule(projectDir); reason != "" {
			return compiled{buildSkip: reason, testSkip: reason}, nil
		}
	}

	// Run build verification
	buildResult := runBuild(projectDir, lang)

	if !buildResult.Success {
		return compiled{}, NewValidationError(
			"complete BUILD",
			fmt.Sprintf("build failed with %d compilation errors", buildResult.ExitCode),
			fmt.Sprintf("Fix compilation errors:\n%s\n\nThen re-run: wayfinder session complete-phase BUILD", buildResult.Output),
		)
	}
	var result compiled
	if buildResult.Skipped {
		result.buildSkip = buildResult.SkipReason
	}

	// Run test verification
	testResult, err := runTests(projectDir, lang)
	if err != nil {
		return compiled{}, NewValidationError(
			"complete BUILD",
			fmt.Sprintf("failed to run test command: %v", err),
			"Check test framework installation and try again",
		)
	}

	if !testResult.Success {
		return compiled{}, NewValidationError(
			"complete BUILD",
			fmt.Sprintf("tests failed with %d failures", testResult.FailureCount),
			fmt.Sprintf("Fix failing tests:\n%s\n\nThen re-run: wayfinder session complete-phase BUILD", testResult.Output),
		)
	}
	if testResult.Skipped {
		result.testSkip = testResult.SkipReason
	}
	result.testCount = testResult.TestCount
	return result, nil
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
		// Last: a go.work alone is a workspace of modules below it, and a
		// root that also holds an application's manifest builds as that.
		{"go.work", "go"},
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
		case ".ts", ".tsx":
			langCounts["typescript"]++
		case ".js", ".jsx":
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

// parseJSTestOutput parses Jest/Mocha output
// Looks for "✓ test name" or "✗ test name"
func parseJSTestOutput(lines []string) (testCount, failureCount int) {
	for _, line := range lines {
		if strings.Contains(line, "✓") || strings.Contains(line, "PASS") {
			testCount++
		} else if strings.Contains(line, "✗") || strings.Contains(line, "FAIL") {
			testCount++
			failureCount++
		}
	}
	return testCount, failureCount
}

// parseRustTestOutput parses Cargo test output
// Looks for "test result: ok. X passed"
func parseRustTestOutput(lines []string) (testCount, failureCount int) {
	for _, line := range lines {
		if strings.Contains(line, "test result:") {
			// Extract test count from "X passed; Y failed"
			parts := strings.Split(line, ".")
			if len(parts) > 1 {
				stats := parts[1]
				if strings.Contains(stats, "passed") {
					fmt.Sscanf(stats, " %d passed", &testCount)
				}
				if strings.Contains(stats, "failed") {
					fmt.Sscanf(stats, " %d passed; %d failed", &testCount, &failureCount)
				}
			}
		}
	}
	return testCount, failureCount
}

// parseJavaTestOutput parses Maven/Gradle test output
// Looks for "Tests run: X, Failures: Y"
func parseJavaTestOutput(lines []string) (testCount, failureCount int) {
	for _, line := range lines {
		if strings.Contains(line, "Tests run:") {
			fmt.Sscanf(line, "Tests run: %d, Failures: %d", &testCount, &failureCount)
		}
	}
	return testCount, failureCount
}
