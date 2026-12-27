package validator

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/vbonnet/dear-agent/internal/markdownvisible"
)

var (
	// Only the research template's labels end a continuation. Prose and
	// lesson identifiers can contain colons too.
	researchFieldRe       = regexp.MustCompile(`(?i)^[ \t]*(?:[-*+][ \t]+)?(?:\*\*|__)?(?:decision|overlap|reuse strategy|tools used|repositories searched|keywords used|what it does)(?:\*\*|__)?:`)
	autolinkRe            = regexp.MustCompile(`^<[A-Za-z][A-Za-z0-9+.-]{1,31}:[^<>[:space:][:cntrl:]]+>`)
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
	lines, found := priorLessonLines(data)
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

// priorLessonLines only examines visible prose. The shared CommonMark reader
// understands list nesting, indented examples, fenced code and HTML comments.
func priorLessonLines(data []byte) ([]string, bool) {
	var lines []string
	level := 0
	for _, source := range markdownvisible.Lines(data) {
		if !source.Visible {
			continue
		}
		line := source.Text
		if level == 0 {
			if m := priorLessonsHeadingRe.FindStringSubmatch(line); m != nil {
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

// lessonFieldAnswered reports whether a field says something, on its own line
// or in the lines that follow it up to the next field. An unfilled
// "<placeholder>" is not an answer.
func lessonFieldAnswered(value string, following []string) bool {
	if strings.TrimSpace(value) == "" {
		for _, line := range following {
			if researchFieldRe.MatchString(line) || anyHeadingRe.MatchString(line) || lessonFieldRe.MatchString(line) {
				return false
			}
			if value = strings.TrimLeft(line, " \t-*+"); strings.TrimSpace(value) != "" {
				break
			}
		}
	}
	text := strings.Trim(strings.TrimSpace(value), " \t*_`")
	return text != "" && (!strings.HasPrefix(text, "<") || autolinkRe.MatchString(text))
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
