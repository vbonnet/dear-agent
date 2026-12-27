// Package validator provides validator-related functionality.
package validator

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/boundedexec"
)

const (
	maxCodeFileSizeBytes = 10485760 // 10MB limit for code files
	buildTimeoutMinutes  = 5        // SPEC-defined build timeout
	testTimeoutMinutes   = 10       // SPEC-defined test timeout
	cacheExpiryHours     = 24       // SPEC-defined cache expiry

	// codeVerificationCacheID names Gate 9's one cache entry.
	codeVerificationCacheID = "gate9-verification"
)

// CodeVerificationCache represents cache entry for bead code verification.
// SourceHash covers every Gate 9 input; see calculateFilesHash.
type CodeVerificationCache struct {
	BeadID          string    `json:"bead_id"`
	SourceHash      string    `json:"source_hash"`
	BuildPassed     bool      `json:"build_passed"`
	TestPassed      bool      `json:"test_passed"`
	ArtifactsPassed bool      `json:"artifacts_passed"`
	LastVerified    time.Time `json:"last_verified"`
	// Checkout is gateEvidence for the run that passed: a run in another
	// directory, on another commit or with another toolchain does not reuse
	// the pass.
	Checkout string `json:"checkout"`
}

// validateCodeDeliverables checks code deliverables for all beads in current phase.
// Returns ValidationError if any verification check fails.
// This is Gate 9: Working Code Verification. It builds and tests the code
// target, the repository that holds the change and the build directories in
// it that cover the change, and keeps its cache in projectDir, so a check
// never leaves files in the code repository.
func validateCodeDeliverables(phaseName, projectDir string, code codeTarget, ledger *GateLedger) error {
	codeDir := code.dir
	// ADR-001 scopes the build and test commands to BUILD completion: they are
	// evidence that an implementation works. Every other phase delivers prose,
	// so running the project's whole toolchain there verifies nothing about the
	// deliverable while costing the full build and test suite of whatever
	// repository the session happens to live in.
	if !phaseRunsCodeVerification(phaseName) {
		fmt.Fprintf(os.Stderr, "ℹ️  Gate 9: %s has no code deliverables - skipping build and test verification\n", phaseName)
		ledger.skip(GateCodeVerification, "no code deliverables in "+phaseName)
		return nil
	}

	// Find all code files in the code repository
	codeFiles, err := findCodeFiles(codeDir)
	if err != nil {
		return NewValidationError(
			"complete "+phaseName,
			fmt.Sprintf("failed to find code files: %v", err),
			"Check project directory permissions",
		)
	}

	// Graceful degradation: if no code files found, warn but don't block
	if len(codeFiles) == 0 {
		fmt.Fprintf(os.Stderr, "⚠️  No code files found in project - skipping Gate 9 verification\n")
		ledger.skip(GateCodeVerification, "no code files")
		return nil
	}

	// Each build directory runs the toolchain its manifest names, as the
	// build and tests gates pick it, else its most common source extension.
	targets := gate9Targets(code, codeFiles)
	var notes dirNotes
	for _, target := range targets {
		notes.add(target.dir, target.skip, "")
	}
	single := code.note() == ""
	if !notes.ran {
		ledger.skip(GateCodeVerification, notes.skipNote(single))
		return nil
	}

	// Check cache (skip validation if files and checkout unchanged). The hash
	// covers codeDir's code and build inputs; the cache lives in projectDir.
	run := startGate9Run(projectDir, codeDir, targets, codeFiles)
	if run.cached {
		// The pass is bound to these directories and toolchains, so their
		// outcomes are the ones the cached run recorded.
		fmt.Fprintf(os.Stderr, "✓ Gate 9 verification passed (cached)\n")
		note := "cached"
		if where := notes.note(single); where != "" {
			note += "; " + where
		}
		ledger.pass(GateCodeVerification, note)
		return nil
	}

	if err := verifyBuilds(targets); err != nil {
		return err
	}

	run.storePass()

	fmt.Fprintf(os.Stderr, "✓ Gate 9 verification passed\n")
	ledger.pass(GateCodeVerification, notes.note(single))
	return nil
}

// gate9Target is one build directory and the toolchain Gate 9 runs there, or
// why it runs none.
type gate9Target struct {
	dir, language, skip string
}

// gate9Targets picks the toolchain for each of the target's build directories
// on its own, so a JavaScript application at the root does not send npm into
// a nested Go module. codeFiles are the code files of code.dir.
func gate9Targets(code codeTarget, codeFiles []string) []gate9Target {
	targets := make([]gate9Target, 0, len(code.builds))
	for _, dir := range code.builds {
		target := gate9Target{dir: dir}
		files := codeFiles
		if dir != code.dir {
			var err error
			if files, err = findCodeFiles(dir); err != nil {
				target.skip = fmt.Sprintf("failed to find code files: %v", err)
				targets = append(targets, target)
				continue
			}
		}
		language, err := gateLanguage(dir, files)
		switch _, supported := buildCommandFor(language); {
		case len(files) == 0:
			target.skip = "no code files"
		case err != nil:
			// Unsupported language - graceful degradation
			fmt.Fprintf(os.Stderr, "⚠️  %v in %s - skipping Gate 9 verification there\n", err, dir)
			target.skip = "unsupported language"
		case language == "go" && goWithoutModule(dir) != "":
			target.skip = goWithoutModule(dir)
		case !supported:
			// Recorded as a skip: no Gate 9 command reads this language's code.
			fmt.Fprintf(os.Stderr, "⚠️  Gate 9 has no build or test commands for %s - skipping Gate 9 verification in %s\n", language, dir)
			target.skip = "no Gate 9 commands for " + language
		default:
			target.language = language
		}
		targets = append(targets, target)
	}
	return targets
}

// verifyBuilds runs the build and test commands (test hygiene gate) and
// verifies the artifacts in each target directory with a toolchain.
func verifyBuilds(targets []gate9Target) error {
	for _, target := range targets {
		if target.skip != "" {
			continue
		}
		if err := runBuildCommand(target.dir, target.language); err != nil {
			return err
		}
		if err := runTestCommand(target.dir, target.language); err != nil {
			return err
		}
		if err := validateArtifactsExist(target.dir, target.language); err != nil {
			return err
		}
	}
	return nil
}

// gate9Run is one Gate 9 run's cache bookkeeping: the evidence a pass would
// stand for, the input hash before the commands ran, and whether the checkout
// may be cached at all.
type gate9Run struct {
	projectDir, codeDir string
	head, evidence      string
	inputHash           string
	cacheable, cached   bool
}

// startGate9Run reads the checkout and the cache before the commands run. The
// evidence names every target directory and its toolchain, so a change that
// selects other modules on the same commit is verified again.
func startGate9Run(projectDir, codeDir string, targets []gate9Target, codeFiles []string) gate9Run {
	run := gate9Run{projectDir: projectDir, codeDir: codeDir}
	run.head, run.cacheable = gateCheckout(codeDir, projectDir)
	evidence := make([]string, 0, len(targets))
	for _, target := range targets {
		language := target.language
		if target.skip != "" {
			language = "-"
		}
		evidence = append(evidence, gateEvidence(target.dir, run.head, language))
	}
	run.evidence = strings.Join(evidence, ", ")
	cache, inputHash, hit := checkCodeVerificationCache(projectDir, codeDir, codeFiles)
	run.inputHash = inputHash
	run.cached = run.cacheable && hit && cache.Checkout == run.evidence && cache.BuildPassed && cache.TestPassed && cache.ArtifactsPassed
	return run
}

// storePass caches the pass, which is not critical, so a failure only warns.
// It stores nothing unless the checkout was cacheable before the commands and
// is still cacheable, on the same commit, after them.
func (r gate9Run) storePass() {
	if head, cacheable := gateCheckout(r.codeDir, r.projectDir); !r.cacheable || !cacheable || head != r.head {
		fmt.Fprintf(os.Stderr, "ℹ️  Gate 9: the checkout has uncommitted build inputs or changed during verification - not caching this pass\n")
		return
	}
	if err := cacheVerifiedPass(r.projectDir, r.codeDir, r.inputHash, r.evidence); err != nil {
		fmt.Fprintf(os.Stderr, "⚠️  Failed to update verification cache: %v\n", err)
	}
}

// phaseRunsCodeVerification reports whether a phase produces code deliverables,
// and therefore whether Gate 9 should shell out to the project's toolchain.
// See ADR-001: the gate verifies BUILD completion.
func phaseRunsCodeVerification(phaseName string) bool {
	return phaseName == "BUILD"
}

// codeFileExtensions are the source extensions Gate 9 recognises, from the
// canonical SPEC contract. The code-change check counts the same files as a
// change, so the two cannot disagree about what code is.
var codeFileExtensions = map[string]bool{
	".go":   true,
	".py":   true,
	".js":   true,
	".jsx":  true,
	".ts":   true,
	".tsx":  true,
	".rs":   true,
	".c":    true,
	".cpp":  true,
	".cc":   true,
	".cxx":  true,
	".java": true,
}

// isCodeFile reports whether a file name has a source extension Gate 9
// recognises. Test files are source files too.
func isCodeFile(name string) bool { return codeFileExtensions[filepath.Ext(name)] }

// findCodeFiles recursively finds all code files in project directory, whatever
// the directory itself is called: a session can live in a hidden worktree.
// Returns list of absolute file paths.
func findCodeFiles(projectDir string) ([]string, error) {
	var codeFiles []string

	// Walk project directory
	err := filepath.Walk(projectDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// Skip directories
		if info.IsDir() {
			if path != projectDir && skipsCodeDir(info.Name()) {
				return filepath.SkipDir
			}
			return nil
		}

		if isCodeFile(path) {
			codeFiles = append(codeFiles, path)
		}

		return nil
	})

	if err != nil {
		return nil, err
	}

	return codeFiles, nil
}

// skipsCodeDir reports whether a directory holds no code of the project's own:
// hidden directories and the common build and dependency directories.
func skipsCodeDir(name string) bool {
	return strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor" || name == "target"
}

// validateFilesExist verifies all extracted file paths exist on filesystem.
// Returns ValidationError if any file missing or security check fails.
func validateFilesExist(projectDir string, filePaths []string) error {
	var missingFiles []string

	for _, path := range filePaths {
		// Security: validate path (reject ../, absolute paths outside project)
		if err := validatePath(projectDir, path); err != nil {
			return NewValidationError(
				"complete phase",
				fmt.Sprintf("invalid file path: %s", path),
				fmt.Sprintf("Security: %v", err),
			)
		}

		// Construct absolute path
		absPath := filepath.Join(projectDir, path)

		// Check file exists
		info, err := os.Stat(absPath)
		if err != nil {
			if os.IsNotExist(err) {
				missingFiles = append(missingFiles, path)
				continue
			}
			return NewValidationError(
				"complete phase",
				fmt.Sprintf("failed to check file: %s", path),
				fmt.Sprintf("Error: %v", err),
			)
		}

		// Security: check file size (10MB limit)
		if info.Size() > maxCodeFileSizeBytes {
			sizeMB := float64(info.Size()) / 1048576.0
			return NewValidationError(
				"complete phase",
				fmt.Sprintf("file too large: %s (%.1fMB > 10MB)", path, sizeMB),
				"Reduce file size or split into smaller files",
			)
		}
	}

	if len(missingFiles) > 0 {
		missingList := "\n"
		for _, file := range missingFiles {
			missingList += fmt.Sprintf("  - %s (claimed in outcome, not found on filesystem)\n", file)
		}

		return NewValidationError(
			"complete phase",
			fmt.Sprintf("❌ Gate 9 Failed: Working Code Verification\n\nFiles claimed in bead outcome don't exist:%s", missingList),
			"Resolution:\n1. Create missing files, or\n2. Update bead outcome to reflect actual files modified\n\nRun: bd edit <bead-id>",
		)
	}

	return nil
}

// validatePath checks if path is safe (no path traversal, within project directory).
func validatePath(projectDir, path string) error {
	// Reject ../ (path traversal)
	if strings.Contains(path, "..") {
		return fmt.Errorf("path traversal detected: %s", path)
	}

	// Clean path
	cleanPath := filepath.Clean(path)

	// Construct absolute path
	absPath := filepath.Join(projectDir, cleanPath)

	// Verify path is within project directory
	if !strings.HasPrefix(absPath, projectDir) {
		return fmt.Errorf("path outside project: %s", path)
	}

	return nil
}

// detectLanguage detects programming language from file extensions.
// Returns language identifier (e.g., "go", "python", "javascript").
func detectLanguage(filePaths []string) (string, error) {
	// Count language extensions
	langCounts := make(map[string]int)

	for _, path := range filePaths {
		ext := filepath.Ext(path)

		switch ext {
		case ".go":
			langCounts["go"]++
		case ".py":
			langCounts["python"]++
		case ".js", ".jsx", ".ts", ".tsx":
			langCounts["javascript"]++
		case ".rs":
			langCounts["rust"]++
		case ".c", ".cpp", ".cc", ".cxx":
			langCounts["c++"]++
		}
	}

	// Find most common language (simple majority)
	var maxLang string
	var maxCount int

	for lang, count := range langCounts {
		if count > maxCount {
			maxLang = lang
			maxCount = count
		}
	}

	if maxLang == "" {
		return "", fmt.Errorf("no recognized language extensions found")
	}

	return maxLang, nil
}

// gateCommand names the fixed build and test command for a language, or
// reports that the language needs no such step.
type gateCommand struct {
	name string
	args []string
	skip bool
}

// buildCommandFor returns the fixed build command for a language.
func buildCommandFor(language string) (gateCommand, bool) {
	switch language {
	case "go":
		return gateCommand{name: "go", args: []string{"build", "./..."}}, true
	case "python":
		// Python is interpreted, no build step needed.
		return gateCommand{skip: true}, true
	case "javascript":
		return gateCommand{name: "npm", args: []string{"run", "build"}}, true
	case "rust":
		return gateCommand{name: "cargo", args: []string{"build"}}, true
	case "c++":
		return gateCommand{name: "make", args: []string{"build"}}, true
	default:
		return gateCommand{}, false
	}
}

// testCommandFor returns the fixed test command for a language.
func testCommandFor(language string) (gateCommand, bool) {
	switch language {
	case "go":
		return gateCommand{name: "go", args: []string{"test", "./..."}}, true
	case "python":
		return gateCommand{name: "pytest"}, true
	case "javascript":
		return gateCommand{name: "npm", args: []string{"test"}}, true
	case "rust":
		return gateCommand{name: "cargo", args: []string{"test"}}, true
	case "c++":
		return gateCommand{name: "make", args: []string{"test"}}, true
	default:
		return gateCommand{}, false
	}
}

// runBuildCommand executes the build command under a real wall-clock bound.
// Returns ValidationError if the build fails or times out.
func runBuildCommand(projectDir, language string) error {
	spec, supported := buildCommandFor(language)
	if !supported {
		fmt.Fprintf(os.Stderr, "⚠️  Unsupported language: %s - skipping build verification\n", language)
		return nil
	}
	if spec.skip {
		return nil
	}

	res := boundedexec.Command{
		Dir:     projectDir,
		Label:   "Gate 9 build",
		Name:    spec.name,
		Args:    spec.args,
		Timeout: buildTimeoutMinutes * time.Minute,
	}.Run()

	if res.TimedOut {
		return NewValidationError(
			"complete phase",
			fmt.Sprintf("❌ Gate 9 Failed: Build Verification\n\nBuild timeout (%d minutes)", buildTimeoutMinutes),
			"Optimize build performance or increase timeout in V2",
		)
	}
	if res.Err != nil {
		line := spec.commandLine()
		return NewValidationError(
			"complete phase",
			fmt.Sprintf("❌ Gate 9 Failed: Build Verification\n\nBuild command failed: %s\n\nExit code: %v\nOutput:\n%s", line, res.Err, res.Output),
			fmt.Sprintf("Resolution:\nFix build errors before completing phase\n\nRun: %s", line),
		)
	}

	return nil
}

// runTestCommand executes the test command under a real wall-clock bound, with
// test hygiene enforcement.
// Returns ValidationError if tests fail, skip, or time out.
func runTestCommand(projectDir, language string) error {
	spec, supported := testCommandFor(language)
	if !supported {
		fmt.Fprintf(os.Stderr, "⚠️  Unsupported language: %s - skipping test verification\n", language)
		return nil
	}

	res := boundedexec.Command{
		Dir:     projectDir,
		Label:   "Gate 9 test hygiene",
		Name:    spec.name,
		Args:    spec.args,
		Timeout: testTimeoutMinutes * time.Minute,
	}.Run()

	if res.TimedOut {
		return NewValidationError(
			"complete phase",
			fmt.Sprintf("❌ Gate 9 Failed: Test Hygiene Verification\n\nTest timeout (%d minutes)", testTimeoutMinutes),
			"Optimize test performance or increase timeout in V2",
		)
	}
	if res.Err != nil {
		// Test hygiene gate: exit code non-zero = failures OR skips
		line := spec.commandLine()
		return NewValidationError(
			"complete phase",
			fmt.Sprintf("❌ Gate 9 Failed: Test Hygiene Verification\n\nTest command failed: %s\n\nExit code: %v\nOutput:\n%s", line, res.Err, res.Output),
			testHygieneRemediation(line),
		)
	}

	return nil
}

// commandLine renders the command the way an operator would retype it.
func (g gateCommand) commandLine() string {
	return strings.TrimSpace(g.name + " " + strings.Join(g.args, " "))
}

// testHygieneRemediation returns remediation message for test hygiene gate failures.
func testHygieneRemediation(testCmd string) string {
	return fmt.Sprintf(`Resolution (Test Hygiene Gate):
1. Fix code bugs (if test failures expose bugs in implementation)
2. Fix test bugs (if failures are due to bugs in test code)
3. Rewrite tests (if code changed and tests need updating)
4. Delete obsolete tests (if tests are no longer applicable)

Pre-existing failures compound and erode confidence - zero tolerance.

Run: %s`, testCmd)
}

// validateArtifactsExist verifies build artifacts exist on filesystem.
// Returns ValidationError if expected artifacts missing.
func validateArtifactsExist(projectDir, language string) error {
	var expectedArtifacts []string

	switch language {
	case "go":
		// Go builds to binary, check for executable
		// Simplified: assume successful build created artifacts
		return nil
	case "python":
		// Python has no build artifacts
		return nil
	case "javascript":
		// Check for dist/ or build/ directory
		expectedArtifacts = []string{"dist/", "build/"}
	case "rust":
		// Check for target/debug/ or target/release/
		expectedArtifacts = []string{"target/debug/", "target/release/"}
	case "c++":
		// Check for compiled objects (*.o, *.so, *.a)
		// Simplified: assume successful build created artifacts
		return nil
	default:
		// Unsupported language - graceful degradation
		return nil
	}

	// Check if any expected artifact exists. A member of a Cargo workspace
	// builds into the workspace root's target directory, a directory above
	// it with its own Cargo.toml.
	dirs := []string{projectDir}
	if language == "rust" {
		for parent := filepath.Dir(projectDir); parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
			if fileExists(filepath.Join(parent, "Cargo.toml")) {
				dirs = append(dirs, parent)
			}
		}
	}
	found := false
	for _, dir := range dirs {
		for _, artifact := range expectedArtifacts {
			if _, err := os.Stat(filepath.Join(dir, artifact)); err == nil {
				found = true
			}
		}
	}

	if !found && len(expectedArtifacts) > 0 {
		artifactList := "\n"
		for _, artifact := range expectedArtifacts {
			artifactList += fmt.Sprintf("  - %s\n", artifact)
		}

		return NewValidationError(
			"complete phase",
			fmt.Sprintf("❌ Gate 9 Failed: Artifact Verification\n\nBuild artifacts not found.\n\nExpected artifacts for %s projects:%s", language, artifactList),
			"Resolution:\nEnsure build command generates artifacts\n\nRun build command again",
		)
	}

	return nil
}

// checkCodeVerificationCache checks for a valid cached Gate 9 result for
// codeFiles under codeRoot, reading the cache from projectDir. It returns
// the current input hash, or "" when the inputs could not be hashed, so a miss
// can store it without hashing the tree again. The cache is a hit only when
// the stored hash equals that hash.
func checkCodeVerificationCache(projectDir, codeRoot string, codeFiles []string) (*CodeVerificationCache, string, bool) {
	inputHash, err := calculateFilesHash(codeRoot, codeFiles)
	if err != nil {
		// Hash calculation failed - treat as miss, and store nothing
		return nil, "", false
	}

	cachePath := filepath.Join(projectDir, ".wayfinder-cache", "code-verification", codeVerificationCacheID+".json")

	// Read cache file
	data, err := os.ReadFile(cachePath)
	if err != nil {
		// Cache doesn't exist - cache miss
		return nil, inputHash, false
	}

	// Parse cache
	var cache CodeVerificationCache
	if err := json.Unmarshal(data, &cache); err != nil {
		// Corrupted cache - treat as miss
		fmt.Fprintf(os.Stderr, "⚠️  Corrupted code verification cache %s: %v\n", cachePath, err)
		return nil, inputHash, false
	}

	// Check the SPEC-defined 24-hour cache expiry.
	if time.Since(cache.LastVerified) > cacheExpiryHours*time.Hour {
		// Cache expired - treat as miss
		return nil, inputHash, false
	}

	// Inputs changed, or the entry predates the current hash format - miss
	if cache.SourceHash != inputHash {
		return nil, inputHash, false
	}

	// Cache hit
	return &cache, inputHash, true
}

// cacheVerifiedPass stores a pass for the inputs whose hash was inputHash before
// the build ran, if codeRoot still holds exactly those inputs. When the run or
// anyone else changed them meanwhile, no single state of the tree was built and
// tested, so nothing is stored and the next run verifies again. The same holds
// for an empty inputHash, which means the inputs could not be hashed. checkout
// is the gateEvidence stored with the pass, so only a run in the same
// directory at the same commit with the same toolchain reuses it.
func cacheVerifiedPass(projectDir, codeRoot, inputHash, checkout string) error {
	if inputHash == "" {
		return nil
	}
	after, err := currentInputHash(codeRoot)
	if err != nil {
		return err
	}
	if after != inputHash {
		fmt.Fprintf(os.Stderr, "ℹ️  Gate 9: the code changed during verification - not caching this pass\n")
		return nil
	}
	return updateCodeVerificationCache(projectDir, &CodeVerificationCache{
		BeadID:          codeVerificationCacheID,
		SourceHash:      inputHash,
		BuildPassed:     true,
		TestPassed:      true,
		ArtifactsPassed: true,
		LastVerified:    time.Now(),
		Checkout:        checkout,
	})
}

// updateCodeVerificationCache updates cache with new verification result.
func updateCodeVerificationCache(projectDir string, cache *CodeVerificationCache) error {
	cacheDir := filepath.Join(projectDir, ".wayfinder-cache", "code-verification")
	cachePath := filepath.Join(cacheDir, cache.BeadID+".json")

	// Create cache directory if it doesn't exist
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return fmt.Errorf("failed to create cache directory: %w", err)
	}

	// Marshal cache to JSON
	data, err := json.MarshalIndent(cache, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal cache: %w", err)
	}

	// Write cache file
	if err := os.WriteFile(cachePath, data, 0o600); err != nil {
		return fmt.Errorf("failed to write cache file: %w", err)
	}

	return nil
}
