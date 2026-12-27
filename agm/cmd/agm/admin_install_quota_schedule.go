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
		Long: "Manage the current user's launchd agent or systemd timer. Installation requires codexbar on PATH. Readings use percentages and reset times only. Uninstall leaves the last reading to expire.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			return manageQuotaSchedule(cmd, platform, remove, dry)
		},
	})
	cmd.Flags().BoolVar(&dry, "dry-run", false, "print exact file contents to stdout and paths and actions to stderr without making changes")
	return cmd
}

type quotaFile struct{ path, body string }

func manageQuotaSchedule(cmd *cobra.Command, platform string, remove, dry bool) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	var files []quotaFile
	var stop, start [][]string
	reload := []string{"systemctl", "--user", "daemon-reload"}
	switch platform {
	case "darwin":
		path := filepath.Join(home, "Library", "LaunchAgents", quotaLabel+".plist")
		files = []quotaFile{{path, ""}}
		stop = [][]string{{"launchctl", "bootout", domain + "/" + quotaLabel}}
		start = [][]string{{"launchctl", "bootstrap", domain, path}}
	case "linux":
		config := os.Getenv("XDG_CONFIG_HOME")
		if config == "" {
			config = filepath.Join(home, ".config")
		}
		if !filepath.IsAbs(config) {
			return errors.New("XDG_CONFIG_HOME must be absolute")
		}
		base := filepath.Join(config, "systemd", "user", quotaUnit)
		files = []quotaFile{{base + ".service", ""}, {base + ".timer", ""}}
		stop = [][]string{{"systemctl", "--user", "disable", "--now", quotaUnit + ".timer"}, {"systemctl", "--user", "stop", quotaUnit + ".service"}}
		start = [][]string{reload, {"systemctl", "--user", "enable", "--now", quotaUnit + ".timer"}}
	default:
		return fmt.Errorf("quota scheduling requires macOS or Linux, got %s", platform)
	}
	if !remove {
		if err := renderQuotaSchedule(files, platform, home); err != nil {
			return err
		}
	}
	// Check all destinations before changing either the files or the manager.
	previous := make(map[string][]byte)
	for _, f := range files {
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
		previous[f.path] = current
	}
	run := func(actions [][]string) error {
		for _, args := range actions {
			fmt.Fprintln(cmd.ErrOrStderr(), strings.Join(args, " "))
			if dry {
				continue
			}
			if err := exec.CommandContext(cmd.Context(), args[0], args[1:]...).Run(); err != nil {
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
	if len(previous) > 0 {
		if err := run(stop); err != nil {
			return err
		}
	} else if remove {
		return nil
	}
	// Restore only files we actually replaced if writing or activation fails.
	var written []string
	rollback := func(cause error) error {
		for _, path := range written {
			if body, ok := previous[path]; ok {
				cause = errors.Join(cause, fileutil.AtomicWrite(path, body, 0600))
			} else {
				cause = errors.Join(cause, os.Remove(path))
			}
		}
		if len(previous) == len(files) {
			cause = errors.Join(cause, run(start))
		}
		return cause
	}
	for _, f := range files {
		if remove {
			fmt.Fprintln(cmd.ErrOrStderr(), "remove", f.path)
			if !dry {
				if err := os.Remove(f.path); err != nil && !os.IsNotExist(err) {
					return err
				}
			}
			continue
		}
		fmt.Fprintln(cmd.ErrOrStderr(), "write", f.path)
		if dry {
			if _, err := fmt.Fprint(cmd.OutOrStdout(), f.body); err != nil {
				return err
			}
		} else if err := fileutil.AtomicWrite(f.path, []byte(f.body), 0600); err != nil {
			return rollback(err)
		} else {
			written = append(written, f.path)
		}
	}
	if remove {
		if platform == "linux" {
			return run([][]string{reload})
		}
		return nil
	}
	if err := run(start); err != nil {
		// enable --now can create the enablement link before starting fails.
		if platform == "linux" {
			err = errors.Join(err, run(stop))
		}
		return rollback(err)
	}
	return nil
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
