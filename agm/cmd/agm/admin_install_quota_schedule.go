package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/vbonnet/dear-agent/agm/internal/fileutil"
	"github.com/vbonnet/dear-agent/pkg/llm/quota"
)

const (
	quotaLabel = "com.dear-agent.quota-refresh"
	quotaUnit  = "dear-agent-quota-refresh"
	quotaOwner = "Managed by agm admin install-quota-schedule"
)

func init() {
	adminCmd.AddCommand(newQuotaScheduleCommand(runtime.GOOS, false), newQuotaScheduleCommand(runtime.GOOS, true))
}

func newQuotaScheduleCommand(platform string, remove bool) *cobra.Command {
	action, verb := "install", "Install"
	if remove {
		action, verb = "uninstall", "Uninstall"
	}
	var dry bool
	cmd := skipRootInit(&cobra.Command{
		Use: action + "-quota-schedule", Short: verb + " the per-user five-minute CodexBar refresh job",
		Args: cobra.NoArgs,
		Long: "Manage the current user's launchd agent or systemd timer. Installation requires codexbar on PATH. Readings hold tool names, percentages and times only. The last one stays after an uninstall and expires within 15 minutes.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			return manageQuotaSchedule(cmd, platform, remove, dry)
		},
	})
	cmd.Flags().BoolVar(&dry, "dry-run", false, "print exact file contents to stdout and paths and actions to stderr without making changes")
	return cmd
}

type quotaFile struct{ path, body string }

// quotaSchedule is one platform's job: the files it owns and the scheduler
// commands around them.
type quotaSchedule struct {
	cmd         *cobra.Command
	dry         bool
	files       []quotaFile // the job's own, then the marker
	stop, start [][]string
	stopPartial [][]string        // instead of stop, when the enabled file is missing
	reload      [][]string        // after files are removed, where the manager caches them
	halfDone    bool              // a failed start or stop can still have changed the job
	enabled     string            // the file whose job the manager turns on and off
	previous    map[string][]byte // what was installed before this run
}

func manageQuotaSchedule(cmd *cobra.Command, platform string, remove, dry bool) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	q, err := newQuotaSchedule(platform, home)
	if err != nil {
		return err
	}
	state, err := quota.DefaultStateFilePath()
	if err != nil {
		return err
	}
	q.files = append(q.files, quotaFile{quota.ScheduleMarkerPath(state), "# " + quotaOwner + "\n"})
	q.cmd, q.dry = cmd, dry
	if !remove {
		if err := renderQuotaSchedule(q.files, platform, home); err != nil {
			return err
		}
	}
	// Check all destinations before changing either the files or the manager.
	if err := q.readInstalled(); err != nil {
		return err
	}
	if remove && len(q.previous) == 0 {
		return nil
	}
	if err := q.stopJob(); err != nil {
		// A reinstall that can't go on leaves the earlier job as it was.
		if !remove && q.halfDone {
			err = q.rollback(nil, err)
		}
		return err
	}
	if remove {
		return q.uninstall()
	}
	return q.install()
}

// stopJob stops whatever an earlier install left. The marker alone is reason
// enough to ask, because deleting a job's files doesn't unload it.
func (q *quotaSchedule) stopJob() error {
	switch {
	case len(q.previous) == 0:
		return nil
	case q.stopPartial != nil && q.previous[q.enabled] == nil:
		return q.run(q.stopPartial)
	}
	return q.run(q.stop)
}

func newQuotaSchedule(platform, home string) (*quotaSchedule, error) {
	switch platform {
	case "darwin":
		domain := fmt.Sprintf("gui/%d", os.Getuid())
		path := filepath.Join(home, "Library", "LaunchAgents", quotaLabel+".plist")
		return &quotaSchedule{
			files: []quotaFile{{path, ""}},
			stop:  [][]string{{"launchctl", "bootout", domain + "/" + quotaLabel}},
			start: [][]string{{"launchctl", "bootstrap", domain, path}},
		}, nil
	case "linux":
		config := os.Getenv("XDG_CONFIG_HOME")
		if config == "" {
			config = filepath.Join(home, ".config")
		}
		if !filepath.IsAbs(config) {
			return nil, errors.New("XDG_CONFIG_HOME must be absolute")
		}
		base := filepath.Join(config, "systemd", "user", quotaUnit)
		reload := []string{"systemctl", "--user", "daemon-reload"}
		return &quotaSchedule{
			files:   []quotaFile{{base + ".service", ""}, {base + ".timer", ""}},
			enabled: base + ".timer",
			stop:    [][]string{{"systemctl", "--user", "disable", "--now", quotaUnit + ".timer"}, {"systemctl", "--user", "stop", quotaUnit + ".service"}},
			// Disabling a timer whose file is gone fails, which would block both
			// the repair and the removal of a half-installed job.
			stopPartial: [][]string{{"systemctl", "--user", "stop", quotaUnit + ".timer"}, {"systemctl", "--user", "stop", quotaUnit + ".service"}},
			start:       [][]string{reload, {"systemctl", "--user", "enable", "--now", quotaUnit + ".timer"}},
			reload:      [][]string{reload},
			halfDone:    true,
		}, nil
	default:
		return nil, fmt.Errorf("quota scheduling requires macOS or Linux, got %s", platform)
	}
}

// readInstalled records the job's current files and refuses to go on if one of
// them isn't ours.
func (q *quotaSchedule) readInstalled() error {
	q.previous = make(map[string][]byte)
	for _, f := range q.files {
		info, err := os.Lstat(f.path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unexpected schedule file %s", f.path)
		}
		current, err := os.ReadFile(f.path)
		if err != nil {
			return err
		}
		if !bytes.Contains(current, []byte(quotaOwner)) {
			return fmt.Errorf("refusing to change unmanaged schedule %s", f.path)
		}
		q.previous[f.path] = current
	}
	return nil
}

// wholeJob reports whether every one of the scheduler's own files was installed
// before this run. The marker isn't one of them.
func (q *quotaSchedule) wholeJob() bool {
	for _, f := range q.files[:len(q.files)-1] {
		if _, ok := q.previous[f.path]; !ok {
			return false
		}
	}
	return true
}

func (q *quotaSchedule) run(actions [][]string) error {
	for _, args := range actions {
		fmt.Fprintln(q.cmd.ErrOrStderr(), strings.Join(args, " "))
		if q.dry {
			continue
		}
		if err := exec.CommandContext(q.cmd.Context(), args[0], args[1:]...).Run(); err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) && alreadyStopped(args, exit.ExitCode()) {
				continue
			}
			return fmt.Errorf("%s %s failed: %w", args[0], strings.Join(args[1:], " "), err)
		}
	}
	return nil
}

// alreadyStopped recognizes a manager saying that it doesn't have the job:
// ESRCH from launchctl, "not loaded" from systemctl.
func alreadyStopped(args []string, code int) bool {
	return args[1] == "bootout" && code == 3 || args[0] == "systemctl" && args[2] == "stop" && code == 5
}

func (q *quotaSchedule) install() error {
	var written []string
	for _, f := range q.files {
		fmt.Fprintln(q.cmd.ErrOrStderr(), "write", f.path)
		if q.dry {
			if _, err := fmt.Fprint(q.cmd.OutOrStdout(), f.body); err != nil {
				return err
			}
			continue
		}
		if err := fileutil.AtomicWrite(f.path, []byte(f.body), 0600); err != nil {
			return q.rollback(written, err)
		}
		written = append(written, f.path)
	}
	if err := q.run(q.start); err != nil {
		// enable --now can create the enablement link before starting fails.
		if q.halfDone {
			err = errors.Join(err, q.run(q.stop))
		}
		return q.rollback(written, err)
	}
	return nil
}

// rollback restores only the files this run replaced, then restarts the job
// they described. With no whole job to go back to, the manager still has to
// forget the one that failed.
func (q *quotaSchedule) rollback(written []string, cause error) error {
	for _, path := range written {
		if body, ok := q.previous[path]; ok {
			cause = errors.Join(cause, fileutil.AtomicWrite(path, body, 0600))
		} else {
			cause = errors.Join(cause, os.Remove(path))
		}
	}
	if q.wholeJob() {
		return errors.Join(cause, q.run(q.start))
	}
	return errors.Join(cause, q.run(q.reload))
}

func (q *quotaSchedule) uninstall() error {
	for _, f := range q.files {
		fmt.Fprintln(q.cmd.ErrOrStderr(), "remove", f.path)
		if q.dry {
			continue
		}
		if err := os.Remove(f.path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return q.run(q.reload)
}

// Resolve both binaries and the interactive XDG state path once. Neither
// manager is guaranteed to inherit the operator's shell environment.
func renderQuotaSchedule(files []quotaFile, platform, home string) error {
	agm, err := os.Executable()
	if err != nil {
		return err
	}
	bar, err := exec.LookPath(quota.DefaultCodexBarCommand)
	if err != nil {
		return err
	}
	state, err := quota.DefaultStateFilePath()
	if err != nil {
		return err
	}
	for _, s := range []string{home, agm, bar, state} {
		if !filepath.IsAbs(s) || strings.ContainsAny(s, "\r\n") {
			return errors.New("quota schedule requires absolute single-line paths")
		}
	}
	seconds := strconv.Itoa(int(quota.RefreshPeriod.Seconds()))
	if platform == "darwin" {
		template, err := schedulesFS.ReadFile("schedules/" + quotaLabel + ".plist")
		if err != nil {
			return err
		}
		escape := func(s string) string {
			var b bytes.Buffer
			_ = xml.EscapeText(&b, []byte(s))
			return b.String()
		}
		files[0].body = strings.NewReplacer("__USER_HOME__", escape(home), "__AGM_BINARY__", escape(agm), "__CODEXBAR__", escape(bar), "__STATE_FILE__", escape(state), "__SECONDS__", seconds).Replace(string(template))
		return nil
	}
	// The ':' prefix disables environment expansion. Double '%' specifiers
	// separately, then quote each argument for systemd, without a shell.
	quote := func(path string) string { return strconv.Quote(strings.ReplaceAll(path, "%", "%%")) }
	files[0].body = fmt.Sprintf(`# %s
[Unit]
Description=Refresh subscription quota

[Service]
Type=oneshot
WorkingDirectory=%%h
ExecStart=:%s quota-meter --refresh --state-file %s --scheduled --command %s
TimeoutStartSec=120s
UMask=0077
StandardOutput=null
StandardError=journal
`, quotaOwner, quote(agm), quote(state), quote(bar))
	files[1].body = fmt.Sprintf(`# %s
[Unit]
Description=Refresh subscription quota every five minutes

[Timer]
OnActiveSec=1s
OnUnitActiveSec=%ss
AccuracySec=1s

[Install]
WantedBy=timers.target
`, quotaOwner, seconds)
	return nil
}
