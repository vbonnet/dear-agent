//go:build !unix

package override

import (
	"context"
	"errors"
	"os"
)

// errDurableAuditUnsupported keeps RequireAudited fail-closed on platforms
// without the advisory locking and directory sync the durable audit needs.
var errDurableAuditUnsupported = errors.New("durable override audit is not supported on this platform")

func lockAuditFile(context.Context, *os.File) error {
	return errDurableAuditUnsupported
}

func ownedByCurrentUser(os.FileInfo) bool {
	return false
}
