package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/fileutil"
	"github.com/vbonnet/dear-agent/agm/internal/logging"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/reaper"
	pkgversion "github.com/vbonnet/dear-agent/pkg/version"
)

var logger = logging.DefaultLogger()

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
}

func run() error {
	sessionID := flag.String("session-id", "", "Stable AGM session ID to archive")
	sessionName := flag.String("session", "", "Resolved tmux session name to stop")
	logFile := flag.String("log-file", "", "Log file path")
	sessionsDir := flag.String("sessions-dir", "", "Sessions directory")
	force := flag.Bool("force", false, "Override archive verification guards (propagated from agm session archive --force)")
	keepSandbox := flag.Bool("keep-sandbox", false, "Preserve the session sandbox")
	allowSupervisorReap := flag.Bool("allow-supervisor-reap", false, "Allow typed supervisor recovery archive without --force")
	outcome := flag.String("outcome", "", "Archive outcome: completed, crashed, killed, or gc-stale")
	sweepRepo := flag.String("sweep-repo", "", "Main checkout whose finished worktrees to clean up after archiving")
	expectedRevision := flag.String("expected-revision", "", "Expected AGM VCS revision for detached archive execution")
	checkRevision := flag.String("check-revision", "", "Verify this binary revision and exit")
	startupFD := flag.Int("startup-fd", -1, "File descriptor for detached startup acknowledgement")
	flag.Parse()

	pkgversion.PopulateFromBuildInfo()
	actualRevision := pkgversion.RevisionIdentity(pkgversion.GitCommit)
	if *checkRevision != "" {
		return validateRevision(*checkRevision, actualRevision)
	}
	if *expectedRevision != "" {
		if err := validateRevision(*expectedRevision, actualRevision); err != nil {
			return err
		}
	}

	// Validate required stable-storage and tmux-control identities.
	if err := validateResolvedTargets(*sessionID, *sessionName); err != nil {
		flag.Usage()
		return err
	}
	archiveOutcome, err := parseReaperOutcome(*outcome)
	if err != nil {
		return err
	}

	// Set up logging
	if *logFile != "" {
		f, err := os.OpenFile(*logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return fmt.Errorf("failed to open log file %s: %w", *logFile, err)
		}
		defer func() { _ = f.Close() }()
		// Create logger with file output
		opts := &slog.HandlerOptions{Level: slog.LevelInfo}
		logger = slog.New(slog.NewTextHandler(f, opts))
		slog.SetDefault(logger)
	}

	// Log startup
	logger.Info("Reaper started", "timestamp", time.Now().UTC().Format(time.RFC3339))
	logger.Info("Reaper configuration", "session_id", *sessionID, "tmux_session", *sessionName, "pid", os.Getpid(), "log_file", *logFile, "sessions_dir", *sessionsDir)
	if err := acknowledgeStartup(*startupFD); err != nil {
		return err
	}

	// Create and run reaper
	reapAllowed := *allowSupervisorReap && os.Getenv("AGM_DISPATCHER_SUPERVISOR_REAP") == "1"
	r := reaper.NewWithOptions(*sessionName, *sessionsDir, reaper.ArchiveOptions{
		SessionID:           *sessionID,
		Force:               *force,
		KeepSandbox:         *keepSandbox,
		Outcome:             archiveOutcome,
		AllowSupervisorReap: reapAllowed,
	})
	if err := r.Run(); err != nil {
		return fmt.Errorf("reaper failed: %w", err)
	}

	sweepAfterArchive(*sweepRepo)

	logger.Info("Reaper completed successfully")
	return nil
}

// sweepTimeout is longer than the sweep's own limit, so that it ends by itself.
const sweepTimeout = 10 * time.Minute

// executablePath is replaced in tests, whose binary has no agm beside it.
var executablePath = os.Executable

// sweepAfterArchive cleans up the repository's finished worktrees, if there is
// one. The archive stands whatever happens here, and the periodic sweep covers
// the same worktrees, so a failure is logged and not returned.
func sweepAfterArchive(repo string) {
	if repo == "" {
		return
	}
	if err := sweepRepository(repo); err != nil {
		logger.Warn("Worktree cleanup after archive failed", "repo", repo, "error", err)
	}
}

// sweepRepository runs the installed agm's worktree sweep for one repository. It
// uses the agm next to this binary, whose revision the caller already matched.
func sweepRepository(repo string) error {
	self, err := executablePath()
	if err != nil {
		return fmt.Errorf("locate agm-reaper: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), sweepTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(filepath.Dir(self), "agm"),
		"worktree", "sweep", "--execute", "--repo", repo)
	// Keep the caller's checkout visible to the sweep's self-worktree guard.
	// Fall back to the main checkout if the archive removed the original one.
	if _, err := fileutil.WorkingDir(); err != nil {
		cmd.Dir = repo
	}
	out, err := cmd.CombinedOutput()
	logger.Info("Worktree cleanup after archive", "repo", repo, "output", string(out))
	return err
}

func parseReaperOutcome(value string) (manifest.SessionOutcome, error) {
	outcome, err := manifest.ParseSessionOutcome(value)
	if err != nil {
		return manifest.OutcomeUnknown, fmt.Errorf("invalid --outcome: %w", err)
	}
	return outcome, nil
}

func validateResolvedTargets(sessionID, tmuxSession string) error {
	if tmuxSession == "" {
		return fmt.Errorf("--session flag is required")
	}
	if sessionID == "" {
		return fmt.Errorf("--session-id flag is required")
	}
	return nil
}

func acknowledgeStartup(fd int) error {
	if fd < 0 {
		return nil
	}
	startup := os.NewFile(uintptr(fd), "agm-reaper-startup")
	if startup == nil {
		return fmt.Errorf("invalid startup acknowledgement descriptor %d", fd)
	}
	defer func() { _ = startup.Close() }()
	if _, err := startup.WriteString("ready\n"); err != nil {
		return fmt.Errorf("write startup acknowledgement: %w", err)
	}
	return nil
}

func validateRevision(expected, actual string) error {
	expected = normalizeRevision(expected)
	actual = normalizeRevision(actual)
	if expected == "" || expected == "unknown" || expected == "unknown-dirty" {
		return fmt.Errorf("expected AGM revision is unavailable")
	}
	if actual == "" || actual == "unknown" || actual == "unknown-dirty" {
		return fmt.Errorf("agm-reaper has no embedded VCS revision; expected %s", expected)
	}
	if expected != actual {
		return fmt.Errorf("agm-reaper revision %s does not match AGM revision %s", actual, expected)
	}
	return nil
}

func normalizeRevision(revision string) string {
	return pkgversion.RevisionIdentity(revision)
}
