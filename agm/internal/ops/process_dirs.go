package ops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
	if dirs, err := processDirsFromProc("/proc"); err == nil {
		return dirs, nil
	}
	return processDirsFromLsof()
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
		// Processes of other users, and ones that just exited, are unreadable.
		if dir, err := os.Readlink(filepath.Join(root, e.Name(), "cwd")); err == nil {
			dirs = append(dirs, dir)
		}
	}
	if len(dirs) == 0 {
		// The caller's own process always has a readable working directory.
		return nil, errors.New("no process working directory is readable")
	}
	return dirs, nil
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
