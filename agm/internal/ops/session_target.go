package ops

import (
	"fmt"
	"strings"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

// minTargetIDPrefix is the shortest session-ID prefix a target may name.
// Matching too eagerly would deliver to an unrelated session.
const minTargetIDPrefix = 8

// ambiguousTargetError reports a delivery target that names more than one
// session.
type ambiguousTargetError struct {
	target  string
	matches []string
}

func (e *ambiguousTargetError) Error() string {
	return fmt.Sprintf("recipient %q is ambiguous: matches %s", e.target, strings.Join(e.matches, ", "))
}

// matchSessionTarget is the one definition of which live session a delivery
// target names. Alert routing (AlertRouter.resolveTargetManifest) and direct
// delivery (SendMessage, through findActiveRecipient) both resolve through
// it, so a recipient one of them accepts is a recipient the other accepts.
//
// It searches sessions, the caller's already-fetched list of non-archived
// sessions, across every identifier AGM accepts for a recipient (see
// SendMessageRequest.Recipient), in order:
//
//  1. the session's name, exactly;
//  2. its tmux session name, exactly;
//  3. its name, ignoring case;
//  4. its session ID, or a UUID prefix of at least minTargetIDPrefix
//     characters.
//
// An exact name must never lose to a looser match, so each tier is tried
// only when the ones before it matched nothing. Each tier must match exactly
// one session: a target matching several (two sessions sharing an ID prefix,
// or names differing only in case) is reported as an *ambiguousTargetError
// rather than resolved to whichever the list happened to order first.
// ListSessions orders by recent update, so the same target would otherwise
// silently switch recipients as sessions ran.
//
// Callers try their storage's GetSession ID lookup first; this covers every
// other form of identifier. A nil manifest with a nil error means target
// names no session in the list.
func matchSessionTarget(target string, sessions []*manifest.Manifest) (*manifest.Manifest, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return nil, nil
	}
	tiers := []func(*manifest.Manifest) bool{
		func(m *manifest.Manifest) bool { return strings.TrimSpace(m.Name) == target },
		func(m *manifest.Manifest) bool { return strings.TrimSpace(m.Tmux.SessionName) == target },
		func(m *manifest.Manifest) bool { return strings.EqualFold(strings.TrimSpace(m.Name), target) },
		func(m *manifest.Manifest) bool { return matchesSessionID(m, target) },
	}
	for _, matches := range tiers {
		var found []*manifest.Manifest
		for _, m := range sessions {
			if m != nil && matches(m) {
				found = append(found, m)
			}
		}
		switch len(found) {
		case 0:
			continue
		case 1:
			return found[0], nil
		default:
			names := make([]string, 0, len(found))
			for _, m := range found {
				names = append(names, m.Name)
			}
			return nil, &ambiguousTargetError{target: target, matches: names}
		}
	}
	return nil, nil
}

// matchesSessionID reports whether target is m's session ID or a
// sufficiently long prefix of it.
func matchesSessionID(m *manifest.Manifest, target string) bool {
	id := strings.TrimSpace(m.SessionID)
	if id == "" {
		return false
	}
	if strings.EqualFold(id, target) {
		return true
	}
	return len(target) >= minTargetIDPrefix &&
		len(target) < len(id) &&
		strings.EqualFold(id[:len(target)], target)
}
