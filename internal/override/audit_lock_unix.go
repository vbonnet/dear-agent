//go:build unix

package override

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"
)

const auditLockPollInterval = 10 * time.Millisecond

// lockAuditFile takes an exclusive advisory lock on f. It polls with LOCK_NB
// so a hung holder cannot block the override decision past ctx. The lock is
// released when f is closed.
func lockAuditFile(ctx context.Context, f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return nil
		case errors.Is(err, syscall.EINTR):
			continue
		case !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN):
			return err
		}
		timer := time.NewTimer(auditLockPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func ownedByCurrentUser(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	// #nosec G115 -- effective Unix user IDs are non-negative and Stat_t.Uid is uint32.
	return ok && stat.Uid == uint32(os.Geteuid())
}
