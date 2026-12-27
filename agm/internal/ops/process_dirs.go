package ops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
		return processDirsFromLsof()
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
			return nil, fmt.Errorf("working directory of process %s: %w", e.Name(), err)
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
// any other program of this user. The kernel gives root the entries of programs
// with privileges of their own, such as login helpers, ssh-agent and a browser's
// sandbox. Every desktop has some, and no harness runs that way.
func startedByThisUser(process string) bool {
	info, err := os.Stat(process)
	if err != nil {
		return !hasExited(err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return !ok || stat.Uid != 0 && int(stat.Uid) == os.Geteuid()
}

// processDirsFromLsof tolerates a non-zero exit with output, which lsof uses
// for "some files could not be inspected", and treats no output as a failure.
func processDirsFromLsof() ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), processDirsTimeout)
	defer cancel()
	lsof, err := exec.LookPath("lsof")
	if err != nil {
		lsof = systemLsof
	}
	out, err := exec.CommandContext(ctx, lsof, "-n", "-P", "-a", "-d", "cwd", "-F", "pn").Output()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, fmt.Errorf("running lsof: %w", ctxErr)
	}
	var dirs []string
	for _, p := range sandboxgc.ParseLsofOutput(string(out)) {
		dirs = append(dirs, p.Path)
	}
	if len(dirs) == 0 {
		return nil, fmt.Errorf("lsof listed no working directory: %w", errors.Join(err, errors.New("empty listing")))
	}
	return dirs, nil
}
