package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/git"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/history"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/tracker"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/validator"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

var (
	phaseOutcome       string
	phaseContext       string
	hashMismatchReason string
)

// CompletePhaseCmd is the cobra command that marks a phase as completed.
var CompletePhaseCmd = &cobra.Command{
	Use:   "complete-phase <phase-name>",
	Short: "Mark a phase as completed",
	Long: `Update WAYFINDER-STATUS.md, publish wayfinder.phase.completed event, and optionally commit to git.

Completing SPEC, PLAN, SETUP or BUILD runs the multi-persona review gate
(PLAN blocks on it; the others warn). It runs only when a review backend is
available:
  WAYFINDER_REVIEW_BACKEND  unset or multi-persona-review: needs ANTHROPIC_API_KEY
                            or Vertex AI, otherwise the gate is skipped.
                            claude-cli: reviews with your Claude Code login
                            (uses subscription quota).
  WAYFINDER_REVIEW_MODEL    claude-cli model (default sonnet)
  WAYFINDER_REVIEW_EFFORT   claude-cli effort (default medium)

Example:
  wayfinder session complete-phase PROBLEM --outcome success
  wayfinder session complete-phase PROBLEM --outcome success --context "Completed user research interviews"`,
	Args: cobra.ExactArgs(1),
	RunE: runCompletePhase,
}

func init() {
	CompletePhaseCmd.Flags().StringVar(&phaseOutcome, "outcome", "success", "Phase outcome (success|partial|skipped)")
	CompletePhaseCmd.Flags().StringVar(&phaseContext, "context", "", "Context for git commit message (optional)")
	CompletePhaseCmd.Flags().StringVar(&hashMismatchReason, "reason", "", "Reason for overriding hash mismatch validation (optional)")
}

func runCompletePhase(cmd *cobra.Command, args []string) (retErr error) {
	phaseName := args[0]
	if !validPhaseOutcome(phaseOutcome) {
		return fmt.Errorf("invalid outcome %q (valid: success, partial, skipped)", phaseOutcome)
	}

	// Trace the phase transition. cmd.Context() is always non-nil (cobra
	// defaults to context.Background()); the span is a no-op unless a collector
	// is configured. Span name keeps the SDLC phase transition legible in Jaeger.
	_, span := otel.Tracer("wayfinder").Start(cmd.Context(), "wayfinder.phase.complete",
		trace.WithAttributes(
			attribute.String("phase.name", phaseName),
			attribute.String("phase.outcome", phaseOutcome),
		))
	defer func() {
		if retErr != nil {
			span.SetStatus(codes.Error, retErr.Error())
		}
		span.End()
	}()

	// Get project directory
	projectDir := GetProjectDirectory()

	hist := history.New(projectDir)

	st, err := status.ParseV2FromDir(projectDir)
	if err != nil {
		return fmt.Errorf("failed to read canonical status file: %w", err)
	}

	// Validate phase can be completed
	v := validator.NewValidator(st)
	if err := v.CanCompletePhase(phaseName, projectDir, hashMismatchReason); err != nil {
		// A legacy history rename is part of a successful transition, not
		// validation. Preserve best-effort failure logging only when the
		// canonical log already exists so a rejected completion is read-only.
		currentHistory := filepath.Join(projectDir, history.HistoryFilename)
		if _, statErr := os.Stat(currentHistory); statErr == nil {
			failureData := map[string]any{
				"error":     err.Error(),
				"operation": history.OperationComplete,
			}
			if logErr := hist.AppendEvent(history.EventTypeValidationFailed, phaseName, failureData); logErr != nil {
				fmt.Fprintf(os.Stderr, "Warning: failed to log validation failure: %v\n", logErr)
			}
		}
		return fmt.Errorf("validation failed: %w", err)
	}

	// Update phase status and move the session pointer forward.
	st.UpdatePhase(phaseName, status.PhaseStatusCompleted, phaseOutcome)
	advancedTo, err := advanceWaypoint(st, phaseName)
	if err != nil {
		return err
	}

	// Initialize tracker
	tr, err := tracker.New(st.GetSessionID())
	if err != nil {
		return fmt.Errorf("failed to initialize tracker: %w", err)
	}
	defer func() { _ = tr.Close(context.Background()) }()

	if err := hist.EnsureCurrentFile(); err != nil {
		return fmt.Errorf("prepare history for phase transition: %w", err)
	}

	// Collect phase-specific metadata
	metadata := map[string]interface{}{
		"outcome": phaseOutcome,
	}

	// For BUILD (Implementation), collect code and test file metrics
	if phaseName == "BUILD" {
		metadata["code_files_created"] = countCodeFiles(projectDir)
		metadata["tests_written"] = countTestFiles(projectDir)
	}

	// Publish wayfinder.phase.completed event
	if err := tr.CompletePhase(phaseName, phaseOutcome, metadata); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: failed to publish wayfinder.phase.completed event: %v\n", err)
	}

	// WAY-24: say which verification gates ran and which were skipped, so a
	// skip never reads as a pass. "none" marks a completion no gate verified.
	verification := v.Ledger().Stamp()

	// Log phase completed to history
	completedData := map[string]interface{}{
		"outcome":      phaseOutcome,
		"verification": verification,
	}
	if hashMismatchReason != "" {
		// WAY-23: an override of the methodology hash check is a moved bar,
		// so the reason goes on the record.
		completedData["hash_override_reason"] = hashMismatchReason
	}
	if phaseName == status.PhaseV2Spec {
		// WAY-21/WAY-22: later phases compare the SPEC against this snapshot.
		snapshot, err := validator.SpecSnapshot(projectDir)
		if err != nil {
			return fmt.Errorf("snapshot SPEC deliverables: %w", err)
		}
		completedData[validator.SpecSnapshotKey] = snapshot
	}
	if hashMismatchReason != "" {
		// WAY-23: an override of the methodology hash check is a moved bar,
		// so the reason goes on the record.
		completedData["hash_override_reason"] = hashMismatchReason
	}
	if phaseName == status.PhaseV2Spec {
		// WAY-21/WAY-22: later phases compare the SPEC against this snapshot.
		snapshot, err := validator.SpecSnapshot(projectDir)
		if err != nil {
			return fmt.Errorf("snapshot SPEC deliverables: %w", err)
		}
		completedData[validator.SpecSnapshotKey] = snapshot
	}
	if err := hist.AppendEvent(history.EventTypePhaseCompleted, phaseName, completedData); err != nil {
		if phaseName == status.PhaseV2Spec {
			// Without the snapshot the freeze cannot hold, so a SPEC
			// completion that could not record it must not report success.
			return fmt.Errorf("record SPEC snapshot in history: %w", err)
		}
		if hashMismatchReason != "" {
			// WAY-23: an override without its recorded reason is an
			// unaudited override, so it must not report success either.
			return fmt.Errorf("record hash override reason in history: %w", err)
		}
		fmt.Fprintf(os.Stderr, "Warning: failed to log wayfinder.phase.completed to history: %v\n", err)
	}

	// Write updated STATUS to project directory
	if err := st.WriteTo(projectDir); err != nil {
		return fmt.Errorf("failed to write STATUS file: %w", err)
	}

	// Read the canonical status back and confirm the transition actually
	// landed. Reporting "✅ Phase X completed" and exiting 0 on a write that
	// changed nothing is the fail-silent shape this command was reported for
	// (ce-2sgej); a completion that did not persist must fail loud instead.
	if err := verifyCompletionPersisted(projectDir, phaseName, advancedTo); err != nil {
		return err
	}

	// Create git commit if in a git repository
	gitIntegrator := git.New(projectDir)
	gitIntegrator.SetVerificationStamp(verification)
	if gitIntegrator.IsGitRepo() {
		committed, err := gitIntegrator.CommitPhaseCompletion(phaseName, phaseOutcome, phaseContext)
		switch {
		case err != nil:
			fmt.Fprintf(os.Stderr, "Warning: failed to create git commit: %v\n", err)
		case committed:
			fmt.Println("📝 Git commit created")
		default:
			fmt.Println("📝 No git commit: the repository ignores the Wayfinder markers")
		}
	}

	fmt.Printf("✅ Phase %s completed (%s)\n", phaseName, phaseOutcome)
	fmt.Printf("🔎 Verified: %s\n", verification)
	if advancedTo != phaseName {
		fmt.Printf("➡️  Current waypoint: %s\n", advancedTo)
	} else {
		fmt.Printf("➡️  Current waypoint: %s (final waypoint; close with 'session end')\n", advancedTo)
	}
	return nil
}

// advanceWaypoint moves the session pointer past the phase that just completed
// and returns the waypoint the session now sits on.
//
// Before ce-2sgej nothing in the forward lifecycle ever wrote current_waypoint
// except start-phase, so completing a phase left the pointer parked on it and
// left session status on "planning" for the life of the session. Every read of
// WAYFINDER-STATUS.md then described a session that had never moved, which is
// what made complete-phase read as a silent no-op.
//
// Completing a phase behind the pointer (an out-of-order backfill) leaves the
// pointer where it is: it is already ahead.
func advanceWaypoint(st *status.StatusV2, completedPhase string) (string, error) {
	current := st.GetCurrentWaypoint()
	if current != completedPhase {
		return current, nil
	}

	next, err := st.NextWaypoint()
	if err != nil {
		if errors.Is(err, status.ErrFinalWaypoint) {
			// RETRO is the last waypoint; `session end` owns closing the session.
			return completedPhase, nil
		}
		return "", fmt.Errorf("advance session past %s: %w", completedPhase, err)
	}

	st.SetCurrentWaypoint(next)
	if st.Status == status.StatusV2Planning {
		st.Status = status.StatusV2InProgress
	}
	return next, nil
}

// verifyCompletionPersisted re-reads the canonical status from disk and
// confirms the completion and the pointer advance both survived the write.
func verifyCompletionPersisted(projectDir, phaseName, advancedTo string) error {
	persisted, err := status.ParseV2FromDir(projectDir)
	if err != nil {
		return fmt.Errorf("verify %s completion: re-read canonical status: %w", phaseName, err)
	}
	if got := persisted.GetPhaseStatus(phaseName); got != status.PhaseStatusCompleted {
		return fmt.Errorf("verify %s completion: canonical status still reports phase %q after write", phaseName, got)
	}
	if got := persisted.GetCurrentWaypoint(); got != advancedTo {
		return fmt.Errorf("verify %s completion: current_waypoint is %q after write, want %q", phaseName, got, advancedTo)
	}
	return nil
}

func validPhaseOutcome(outcome string) bool {
	return slices.Contains([]string{status.OutcomeSuccess, status.OutcomePartial, status.OutcomeSkipped}, outcome)
}

// countCodeFiles recursively counts source code files in the project directory.
// Code files are identified by extension: .go, .py, .ts, .js, .rs, .java, .c, .cpp, .rb
// Excludes: node_modules, .venv, venv, vendor, .git, __pycache__, .next, dist, build
func countCodeFiles(root string) int {
	return countFiles(root, isCodeFile)
}

// countTestFiles recursively counts test files in the project directory.
// Test files are identified by patterns:
//   - Go: *_test.go
//   - Python: test_*.py or *_test.py
//   - TypeScript/JavaScript: *.test.ts, *.spec.js, etc.
func countTestFiles(root string) int {
	return countFiles(root, isTestFile)
}

// countFiles walks the directory tree and counts files matching the filter predicate.
func countFiles(root string, filter func(string) bool) int {
	count := 0
	filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil //nolint:nilerr // intentional: caller signals via separate bool/optional
		}
		// Skip excluded directories
		if shouldExcludeDir(path) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if filter(path) {
			count++
		}
		return nil
	})
	return count
}

// isCodeFile returns true if the file is a source code file based on extension.
func isCodeFile(path string) bool {
	ext := filepath.Ext(path)
	codeExtensions := []string{".go", ".py", ".ts", ".js", ".rs", ".java", ".c", ".cpp", ".rb"}
	for _, codeExt := range codeExtensions {
		if ext == codeExt {
			return true
		}
	}
	return false
}

// isTestFile returns true if the file is a test file based on naming patterns.
func isTestFile(path string) bool {
	base := filepath.Base(path)

	// Go: *_test.go
	if strings.HasSuffix(base, "_test.go") {
		return true
	}

	// Python: test_*.py or *_test.py
	if strings.HasSuffix(base, ".py") {
		if strings.HasPrefix(base, "test_") || strings.HasSuffix(base, "_test.py") {
			return true
		}
	}

	// TypeScript/JavaScript: *.test.ts, *.spec.js, etc.
	if strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") {
		return true
	}

	return false
}

// shouldExcludeDir returns true if the path contains an excluded directory.
func shouldExcludeDir(path string) bool {
	excludeDirs := []string{"node_modules", ".venv", "venv", "vendor", ".git", "__pycache__", ".next", "dist", "build"}
	for _, dir := range excludeDirs {
		// Check if path contains the excluded directory
		if strings.Contains(path, string(os.PathSeparator)+dir+string(os.PathSeparator)) ||
			strings.HasSuffix(path, string(os.PathSeparator)+dir) {
			return true
		}
	}
	return false
}
