package validator

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"

	"github.com/vbonnet/dear-agent/internal/markdownvisible"
)

var (
	// Only the research template's labels end a continuation. Prose and
	// lesson identifiers can contain colons too.
	researchFieldRe       = regexp.MustCompile(`(?i)^[ \t]*(?:[-*+][ \t]+)?(?:\*\*|__)?(?:decision|overlap|reuse strategy|tools used|repositories searched|keywords used|what it does)(?:\*\*|__)?:`)
	autolinkRe            = regexp.MustCompile(`^<[A-Za-z][A-Za-z0-9+.-]{1,31}:[^<>[:space:][:cntrl:]]+>`)
	priorLessonsHeadingRe = regexp.MustCompile(`(?i)^prior lessons\b`)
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
	sections := priorLessonSections(data)
	if len(sections) == 0 {
		return priorLessonsError(op, researchDeliverable+" has no Prior lessons section")
	}
	answered := map[string]bool{}
	for _, lines := range sections {
		for i, line := range lines {
			m := lessonFieldRe.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			if lessonFieldAnswered(m[2], lines[i+1:]) {
				answered[strings.ToLower(m[1])] = true
			}
		}
	}
	for _, field := range []string{"Searched", "Found"} {
		if !answered[strings.ToLower(field)] {
			return priorLessonsError(op, fmt.Sprintf("the Prior lessons section has no answer after '%s:'", field))
		}
	}
	return nil
}

// priorLessonSections collects prose from the Prior lessons section and its
// subsections. A field cannot borrow its answer from the next subsection.
// The AST distinguishes actual headings and paragraphs from source that
// produces no prose, such as a link reference definition. The visibility
// reader masks inline comments without changing the AST's byte offsets.
func priorLessonSections(data []byte) [][]string {
	var visible bytes.Buffer
	for i, line := range markdownvisible.Lines(data) {
		if i > 0 {
			visible.WriteByte('\n')
		}
		visible.WriteString(line.Text)
	}

	if visible.Len() != len(data) {
		// Never apply source offsets to a differently sized buffer.
		return nil
	}

	var sections [][]string
	level := 0
	doc := goldmark.DefaultParser().Parse(text.NewReader(data))
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.Blockquote:
			return ast.WalkSkipChildren, nil
		case *ast.Heading:
			if level == 0 {
				title := bytes.TrimSpace(node.Lines().Value(visible.Bytes()))
				if !priorLessonsHeadingRe.Match(title) {
					return ast.WalkContinue, nil
				}
				level = node.Level
			} else if node.Level <= level {
				return ast.WalkStop, nil
			}
			sections = append(sections, nil)
		case *ast.Paragraph, *ast.TextBlock:
			if level > 0 {
				lines := strings.Split(string(node.Lines().Value(visible.Bytes())), "\n")
				last := len(sections) - 1
				sections[last] = append(sections[last], lines...)
			}
		}
		return ast.WalkContinue, nil
	})
	return sections
}

// lessonFieldAnswered reports whether a field says something, on its own line
// or in the lines that follow it up to the next field. An unfilled
// "<placeholder>" is not an answer.
func lessonFieldAnswered(value string, following []string) bool {
	if strings.TrimSpace(value) == "" {
		for _, line := range following {
			if researchFieldRe.MatchString(line) || lessonFieldRe.MatchString(line) {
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
