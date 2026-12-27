package validator

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	priorLessonsHeadingRe = regexp.MustCompile(`(?i)^(#{1,6})\s+prior lessons\b`)
	// lessonFieldRe matches a "Searched:" or "Found:" line, with optional
	// Markdown bold or a list marker in front.
	lessonFieldRe = regexp.MustCompile(`(?i)^[ \t]*(?:[-*+][ \t]+)?(?:\*\*|__)?(searched|found)(?:\*\*|__)?:(?:\*\*|__)?[ \t]*(.*)$`)
)

// validatePriorLessons requires RESEARCH to say which past lessons it looked
// for and what they change. Retrospectives are written at the end of every
// session; this is the point where a later session reads them back. An honest
// "Found: none" passes, because the check is on having looked.
func validatePriorLessons(projectDir, op string) error {
	data, err := os.ReadFile(filepath.Join(projectDir, researchDeliverable))
	if err != nil {
		return NewValidationError(op, fmt.Sprintf("failed to read %s: %v", researchDeliverable, err), "Check file permissions and try again")
	}
	lines, found := sectionLines(string(data), priorLessonsHeadingRe, false)
	if !found {
		return priorLessonsError(op, researchDeliverable+" has no Prior lessons section")
	}
	answered := map[string]bool{}
	for i, line := range lines {
		m := lessonFieldRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if lessonFieldAnswered(m[2], lines[i+1:]) {
			answered[strings.ToLower(m[1])] = true
		}
	}
	for _, field := range []string{"Searched", "Found"} {
		if !answered[strings.ToLower(field)] {
			return priorLessonsError(op, fmt.Sprintf("the Prior lessons section has no answer after '%s:'", field))
		}
	}
	return nil
}

// lessonFieldAnswered reports whether a field says something, on its own line
// or in the lines that follow it up to the next field. An unfilled
// "<placeholder>" is not an answer.
func lessonFieldAnswered(value string, following []string) bool {
	if strings.TrimSpace(value) == "" {
		for _, line := range following {
			if lessonFieldRe.MatchString(line) || anyHeadingRe.MatchString(line) || researchDecisionRe.MatchString(line) {
				return false
			}
			if value = strings.TrimLeft(line, " \t-*+"); strings.TrimSpace(value) != "" {
				break
			}
		}
	}
	text := strings.Trim(strings.TrimSpace(value), " \t*_`")
	return text != "" && !strings.HasPrefix(text, "<")
}

func priorLessonsError(op, problem string) error {
	return NewValidationError(
		op,
		problem,
		"Search the past retrospectives (RETRO-*.md and retrospectives/) for this work's key terms,\n"+
			"then add a '## Prior lessons' section to "+researchDeliverable+" with two fields:\n"+
			"  Searched: where you looked and for which terms\n"+
			"  Found: each lesson that applies, where it is written, and what this session does differently,\n"+
			"         or 'none' if nothing applies",
	)
}
