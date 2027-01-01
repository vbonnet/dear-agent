package mergeloop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// PauseSource is one reason to stop, which the loop consults before every tick
// and again right before each merge: an operator's kill switch, or a broken
// default branch. A loop that finds itself paused starts no further rebase,
// merge, thread resolution, or agent spawn in that tick. A kill switch is for
// stopping autonomous work entirely, quickly, and without editing launchd or
// redeploying a binary.
type PauseSource interface {
	// Paused reports whether this switch is engaged and, if so, why. An error
	// means the switch could not be read; the driver treats that as paused.
	Paused(ctx context.Context) (bool, string, error)
}

// DefaultPauseFile is the local kill-switch path: `touch` it to stop the loop,
// remove it to let the next tick proceed.
func DefaultPauseFile() string {
	return filepath.Join(StateDir(), "mergeloop.paused")
}

// FilePause engages when Path exists. An empty Path never engages.
type FilePause struct{ Path string }

// Paused implements PauseSource.
func (f FilePause) Paused(_ context.Context) (bool, string, error) {
	if f.Path == "" {
		return false, "", nil
	}
	_, err := os.Stat(f.Path)
	switch {
	case err == nil:
		return true, "pause file present: " + f.Path, nil
	case errors.Is(err, os.ErrNotExist):
		return false, "", nil
	default:
		return false, "", fmt.Errorf("checking pause file %s: %w", f.Path, err)
	}
}

// AnyPause engages when any of its sources does. Every source is consulted in
// order; the first engaged or unreadable source decides.
type AnyPause []PauseSource

// Paused implements PauseSource.
func (a AnyPause) Paused(ctx context.Context) (bool, string, error) {
	for _, s := range a {
		if s == nil {
			continue
		}
		paused, reason, err := s.Paused(ctx)
		if err != nil || paused {
			return paused, reason, err
		}
	}
	return false, "", nil
}

// pauseEngaged consults the configured kill switches. It fails closed: a
// switch that cannot be read stops the tick, because an operator who engaged
// it must never be overridden by a transient read failure.
func (d *Driver) pauseEngaged(ctx context.Context) (bool, string) {
	if d.Pause == nil {
		return false, ""
	}
	paused, reason, err := d.Pause.Paused(ctx)
	if err != nil {
		return true, "cannot read kill switch, failing closed: " + err.Error()
	}
	return paused, reason
}

// stopIfPaused reports whether a kill switch is engaged and, if so, records that
// on res and audits it as ev, which names the pull request it held, if any.
func (d *Driver) stopIfPaused(ctx context.Context, ev AuditEvent, res *TickResult) bool {
	paused, reason := d.pauseEngaged(ctx)
	if !paused {
		return false
	}
	res.Paused, res.PauseReason = true, reason
	ev.Action, ev.Detail = "paused", reason
	d.audit(ev)
	return true
}
