package ops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/sandboxgc"
)

const (
	processDirsTimeout = 60 * time.Second
	// systemLsof is where macOS keeps lsof. Scheduled jobs often run with a
	// PATH that leaves /usr/sbin out, and the sweep cannot run without it.
	systemLsof = "/usr/sbin/lsof"
)

// ProcessWorkingDirs returns the working directory of every process this user
// can inspect. It is how a sweep sees sessions that agm did not start: desktop
// apps and CLIs of any harness run in their worktree without a session record.
func ProcessWorkingDirs() ([]string, error) {
	dirs, err := processDirsFromProc("/proc")
	if errors.Is(err, os.ErrNotExist) {
		// Only a system without /proc asks lsof, which would hide any other failure.
		ctx, cancel := context.WithTimeout(context.Background(), processDirsTimeout)
		defer cancel()
		return processDirsFromLsof(ctx)
	}
	return dirs, err
}

func processDirsFromProc(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		process := filepath.Join(root, e.Name())
		dir, err := os.Readlink(filepath.Join(process, "cwd"))
		switch {
		case err == nil:
			dirs = append(dirs, dir)
		case hasExited(err), errors.Is(err, os.ErrPermission) && !startedByThisUser(process):
		default:
			return nil, fmt.Errorf("working directory of process %s (%s): %w", e.Name(), processName(process), err)
		}
	}
	if len(dirs) == 0 {
		// The caller's own process always has a readable working directory.
		return nil, errors.New("no process working directory is readable")
	}
	return dirs, nil
}

func hasExited(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

// startedByThisUser reports whether a process whose directory is hidden runs like
// any other program of this user. The kernel also hides programs with privileges
// of their own from the user who runs them, such as the desktop's session manager,
// ssh-agent and a browser's sandbox. Every desktop has some, and no harness runs
// that way.
func startedByThisUser(process string) bool {
	// The folder of a process always belongs to its user. The link inside it is
	// root's when the program is protected from that user.
	info, err := os.Lstat(filepath.Join(process, "cwd"))
	if err != nil {
		return !hasExited(err)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && int(stat.Uid) != os.Geteuid() {
		return false
	}
	own, err := capabilities("/proc/self", "CapEff")
	if err != nil {
		return true
	}
	held, err := capabilities(process, "CapPrm")
	if err != nil {
		return !hasExited(err)
	}
	return held&^own == 0
}

func processName(process string) string {
	name, err := os.ReadFile(filepath.Join(process, "comm"))
	if err != nil {
		return "name unknown"
	}
	return strings.TrimSpace(string(name))
}

// capabilities reads one of the capability sets in a process's status file.
func capabilities(process, set string) (uint64, error) {
	status, err := os.ReadFile(filepath.Join(process, "status"))
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(status)) {
		if value, found := strings.CutPrefix(line, set+":"); found {
			return strconv.ParseUint(strings.TrimSpace(value), 16, 64)
		}
	}
	return 0, fmt.Errorf("%s has no %s", process, set)
}

// processDirsFromLsof asks lsof, which macOS uses instead of /proc. Its exit
// status says only that something could not be inspected, and it may leave a
// process out without a word. So the listing counts when it has every process of
// this user that was there before lsof ran and still is afterwards.
func processDirsFromLsof(ctx context.Context) ([]string, error) {
	before, err := processesOfThisUser(ctx)
	if err != nil {
		return nil, err
	}
	lsof, err := exec.LookPath("lsof")
	if err != nil {
		lsof = systemLsof
	}
	out, err := exec.CommandContext(ctx, lsof, "-n", "-P", "-a", "-d", "cwd", "-F", "pn").Output()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, fmt.Errorf("running lsof: %w", ctxErr)
	}
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		return nil, fmt.Errorf("running lsof: %w", err)
	}
	after, err := processesOfThisUser(ctx)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, p := range sandboxgc.ParseLsofOutput(string(out)) {
		dirs = append(dirs, p.Path)
		delete(before, p.PID)
	}
	for pid := range before {
		if name, runs := after[pid]; runs {
			return nil, fmt.Errorf("lsof does not say where process %d (%s) works", pid, name)
		}
	}
	return dirs, nil
}

// processesOfThisUser returns the name of each running process of this user, by
// process ID. One that has ended, or is about to, works nowhere.
func processesOfThisUser(ctx context.Context) (map[int]string, error) {
	// Each column has an option of its own, because the ps on macOS takes all
	// that follows the first "=" for that column's title.
	out, err := exec.CommandContext(ctx, "ps", "-ax", "-o", "pid=", "-o", "uid=", "-o", "stat=", "-o", "comm=").Output()
	if err != nil {
		return nil, fmt.Errorf("listing processes with ps: %w", errors.Join(err, ctx.Err()))
	}
	running := map[int]string{}
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) < 4 || fields[1] != strconv.Itoa(os.Geteuid()) {
			continue
		}
		// Z has ended. E, which only macOS has, is on its way.
		if state := fields[2]; strings.HasPrefix(state, "Z") || strings.Contains(state, "E") {
			continue
		}
		pid, err := strconv.Atoi(fields[0])
		if err != nil {
			return nil, fmt.Errorf("listing processes with ps: %w", err)
		}
		running[pid] = filepath.Base(strings.Join(fields[3:], " "))
	}
	if len(running) == 0 {
		return nil, errors.New("listing processes with ps: not even this one is there")
	}
	return running, nil
}
