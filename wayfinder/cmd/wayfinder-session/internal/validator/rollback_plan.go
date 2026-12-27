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
	rollbackHeadingRe = regexp.MustCompile(`(?i)^(#{1,6})\s+rollback\b`)
	anyHeadingRe      = regexp.MustCompile(`^(#{1,6})\s`)
	fenceRe           = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})(.*)$")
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

// rollbackSectionWords counts the words under the first Rollback heading.
func rollbackSectionWords(content string) (int, bool) {
	lines, found := sectionLines(content, rollbackHeadingRe, true)
	return len(strings.Fields(strings.Join(lines, "\n"))), found
}

// sectionLines returns the lines under the first heading that matches heading,
// including its subsections, up to the next heading of the same or a higher
// level. The first group of heading must capture the "#" markers. Lines inside
// fenced code blocks are never headings, so a shell comment such as
// "# restore the previous release" in a code example does not end the section.
// A rollback may contain shell commands. A lesson requires prose outside examples.
func sectionLines(content string, heading *regexp.Regexp, includeFenced bool) ([]string, bool) {
	level := 0
	fence := ""
	var lines []string
	for line := range strings.SplitSeq(content, "\n") {
		if m := fenceRe.FindStringSubmatch(line); m != nil {
			switch {
			case fence == "":
				fence = m[1]
			case closesFence(fence, m[1], m[2]):
				fence = ""
			}
		}
		if fence != "" || fenceRe.MatchString(line) {
			if level > 0 && includeFenced {
				lines = append(lines, line)
			}
			continue
		}
		if level == 0 {
			if m := heading.FindStringSubmatch(line); m != nil {
				level = len(m[1])
			}
			continue
		}
		if m := anyHeadingRe.FindStringSubmatch(line); m != nil && len(m[1]) <= level {
			break
		}
		lines = append(lines, line)
	}
	return lines, level > 0
}

// closesFence reports whether a fence line with the given marker and trailing
// text closes a block opened by open: same character, at least as long, and
// nothing after it but spaces (CommonMark).
func closesFence(open, marker, rest string) bool {
	return marker[0] == open[0] && len(marker) >= len(open) && strings.TrimSpace(rest) == ""
}
