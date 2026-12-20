package validator

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// minRollbackWords is the least a rollback plan can say and still name both
// how to undo the change and what should trigger undoing it.
const minRollbackWords = 15

var (
	rollbackHeadingRe = regexp.MustCompile(`(?im)^(#{1,6})\s+rollback\b.*$`)
	anyHeadingRe      = regexp.MustCompile(`(?m)^(#{1,6})\s`)
)

// requiresRollbackPlan reports whether the session's risk level puts it in the
// critical tier, where BUILD must say how the change is undone.
func requiresRollbackPlan(st *status.StatusV2) bool {
	return st != nil && (st.RiskLevel == status.RiskLevelL || st.RiskLevel == status.RiskLevelXL)
}

// validateRollbackPlan requires an L or XL BUILD to leave a "Rollback" section
// in a BUILD-*.md deliverable: how to undo the change and the signal that
// should trigger it, specific enough to act on without a meeting.
func validateRollbackPlan(projectDir string, st *status.StatusV2) error {
	if !requiresRollbackPlan(st) {
		return nil
	}
	matches, err := filepath.Glob(filepath.Join(projectDir, status.PhaseV2Build+"-*.md"))
	if err != nil {
		return fmt.Errorf("failed to search for BUILD deliverable: %w", err)
	}
	shortest := -1
	for _, path := range matches {
		data, err := os.ReadFile(path)
		if err != nil {
			return NewValidationError("complete BUILD", fmt.Sprintf("failed to read %s: %v", filepath.Base(path), err), "Check file permissions and try again")
		}
		words, found := rollbackSectionWords(string(data))
		if !found {
			continue
		}
		if words >= minRollbackWords {
			return nil
		}
		if shortest < 0 || words > shortest {
			shortest = words
		}
	}
	problem := "risk " + st.RiskLevel + " BUILD has no Rollback section"
	if shortest >= 0 {
		problem = fmt.Sprintf("risk %s BUILD Rollback section is too thin (%d words < %d)", st.RiskLevel, shortest, minRollbackWords)
	}
	return NewValidationError(
		"complete BUILD",
		problem,
		"Add a '## Rollback' section to BUILD-evidence.md that says:\n"+
			"  1. how to undo this change (revert, flag, migration back-out), and\n"+
			"  2. the observable signal that should trigger it, specific enough to act on without a meeting.",
	)
}

// rollbackSectionWords counts the words under the first Rollback heading,
// including its subsections, up to the next heading of the same or a higher
// level.
func rollbackSectionWords(content string) (int, bool) {
	loc := rollbackHeadingRe.FindStringSubmatchIndex(content)
	if loc == nil {
		return 0, false
	}
	level := loc[3] - loc[2]
	body := content[loc[1]:]
	for _, next := range anyHeadingRe.FindAllStringSubmatchIndex(body, -1) {
		if next[3]-next[2] <= level {
			body = body[:next[0]]
			break
		}
	}
	return len(strings.Fields(body)), true
}
