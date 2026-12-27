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
		Long: "Manage the current user's launchd agent or systemd timer. Installation requires codexbar on PATH. Readings use percentages and reset times only. Uninstall also removes the last scheduled reading.",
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
	files       []quotaFile
	stop, start [][]string
	reload      [][]string        // after files are removed, where the manager caches them
	stopOnFail  bool              // a failed start can still leave the job enabled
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
	if len(q.previous) > 0 {
		if err := q.run(q.stop); err != nil {
			return err
		}
	} else if remove {
		return nil
	}
	if remove {
		return q.uninstall()
	}
	return q.install()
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
			files:      []quotaFile{{base + ".service", ""}, {base + ".timer", ""}},
			stop:       [][]string{{"systemctl", "--user", "disable", "--now", quotaUnit + ".timer"}, {"systemctl", "--user", "stop", quotaUnit + ".service"}},
			start:      [][]string{reload, {"systemctl", "--user", "enable", "--now", quotaUnit + ".timer"}},
			reload:     [][]string{reload},
			stopOnFail: true,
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

func (q *quotaSchedule) run(actions [][]string) error {
	for _, args := range actions {
		fmt.Fprintln(q.cmd.ErrOrStderr(), strings.Join(args, " "))
		if q.dry {
			continue
		}
		if err := exec.CommandContext(q.cmd.Context(), args[0], args[1:]...).Run(); err != nil {
			// launchd returns ESRCH for a job already absent from the GUI domain.
			var exit *exec.ExitError
			if args[1] == "bootout" && errors.As(err, &exit) && exit.ExitCode() == 3 {
				continue
			}
			return fmt.Errorf("%s %s failed: %w", args[0], strings.Join(args[1:], " "), err)
		}
	}
	return nil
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
		if q.stopOnFail {
			err = errors.Join(err, q.run(q.stop))
		}
		return q.rollback(written, err)
	}
	return nil
}

// rollback restores only the files this run replaced, then restarts the job
// they described.
func (q *quotaSchedule) rollback(written []string, cause error) error {
	for _, path := range written {
		if body, ok := q.previous[path]; ok {
			cause = errors.Join(cause, fileutil.AtomicWrite(path, body, 0600))
		} else {
			cause = errors.Join(cause, os.Remove(path))
		}
	}
	if len(q.previous) == len(q.files) {
		cause = errors.Join(cause, q.run(q.start))
	}
	return cause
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
	if err := removeScheduledReading(q.cmd, q.dry); err != nil {
		return err
	}
	return q.run(q.reload)
}

// A reading with no job behind it would show as stale from then on. A manual
// one in the same place is left alone.
func removeScheduledReading(cmd *cobra.Command, dry bool) error {
	path, err := quota.DefaultStateFilePath()
	if err != nil {
		return err
	}
	state, err := quota.ReadStateFile(path)
	if err != nil || !state.Scheduled {
		return nil //nolint:nilerr // no readable scheduled reading, nothing to remove
	}
	fmt.Fprintln(cmd.ErrOrStderr(), "remove", path)
	if dry {
		return nil
	}
	return os.Remove(path)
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
