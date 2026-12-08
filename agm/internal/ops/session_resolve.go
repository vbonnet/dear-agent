package ops

import (
	"errors"

	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

// resolveExactThenName resolves a mutation target by exact session ID, then by
// name. The name fallback runs only after storage positively classifies the
// exact ID as absent: redirecting an arbitrary backend failure to a same-name
// row could deliver to, archive, or kill an unrelated session.
func resolveExactThenName(ctx *OpContext, identifier, operation string, activeOnly bool) (*manifest.Manifest, error) {
	m, err := ctx.Storage.GetSession(identifier)
	if err == nil {
		return m, nil
	}
	if !errors.Is(err, dolt.ErrSessionNotFound) {
		return nil, ErrStorageError(operation, err)
	}
	if activeOnly {
		return findActiveByName(ctx, identifier)
	}
	return findByName(ctx, identifier)
}
