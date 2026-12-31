package validator

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"golang.org/x/net/html"
)

var (
	// Only the research template's labels end a continuation. Prose and
	// lesson identifiers can contain colons too.
	researchFieldRe       = regexp.MustCompile(`(?i)^[ \t]*(?:decision|overlap|reuse strategy|tools used|repositories searched|keywords used|what it does):`)
	priorLessonsHeadingRe = regexp.MustCompile(`(?i)^prior lessons\b`)
	inlineBreaks          = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ")
	lessonPlaceholderRe   = regexp.MustCompile(`<[\p{L}_][\p{L}\p{N} _./-]*>`)
	lessonFieldRe         = regexp.MustCompile(`(?i)^[ \t]*(searched|found):[ \t]*(.*)$`)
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
			// A field can appear more than once. One left unfilled is not
			// made up for by another that is answered.
			field := strings.ToLower(m[1])
			earlier, repeated := answered[field]
			answered[field] = lessonFieldAnswered(m[2], lines[i+1:]) && (earlier || !repeated)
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
// produces no prose, such as a link reference definition.
func priorLessonSections(data []byte) [][]string {
	var sections [][]string
	level := 0
	doc := goldmark.DefaultParser().Parse(text.NewReader(data))
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node := n.(type) {
		case *ast.HTMLBlock, *ast.FencedCodeBlock, *ast.CodeBlock, *ast.Blockquote, *ast.ThematicBreak:
			// Comments add no rendered content. Other blocks, including a
			// standalone <lesson> tag, end a field's continuation. Otherwise
			// an unrelated paragraph could complete an empty answer.
			htmlBlock, ok := node.(*ast.HTMLBlock)
			if level > 0 && (!ok || htmlBlock.HTMLBlockType != ast.HTMLBlockType2) {
				sections = append(sections, nil)
			}
			return ast.WalkSkipChildren, nil
		case *ast.Heading:
			if level == 0 {
				title := strings.TrimSpace(lessonProse(node, data))
				if !priorLessonsHeadingRe.MatchString(title) {
					return ast.WalkContinue, nil
				}
				level = node.Level
			} else if node.Level <= level {
				return ast.WalkStop, nil
			}
			sections = append(sections, nil)
		case *ast.Paragraph, *ast.TextBlock:
			if level > 0 {
				lines := strings.Split(lessonProse(node, data), "\n")
				last := len(sections) - 1
				sections[last] = append(sections[last], lines...)
			}
		}
		return ast.WalkContinue, nil
	})
	return sections
}

// lessonProse keeps visible link labels, not their destinations, and
// preserves the line boundaries that separate fields. A literal example in
// a code span can answer a field, but must not introduce one.
func lessonProse(block ast.Node, source []byte) string {
	var out strings.Builder
	var placeholders map[*ast.RawHTML]bool
	_ = ast.Walk(block, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if _, ok := n.(*ast.CodeSpan); ok {
			out.WriteByte('`')
		}
		if !entering {
			return ast.WalkContinue, nil
		}
		switch inline := n.(type) {
		case *ast.Text:
			raw := inline.Value(source)
			value := string(raw)
			_, literal := inline.Parent().(*ast.CodeSpan)
			if !literal {
				value = lessonInlineText(raw)
			}
			// Only a real paragraph line break starts another field. A
			// newline inside a code span or an entity stays inline.
			out.WriteString(inlineBreaks.Replace(value))
			if !literal && (inline.SoftLineBreak() || inline.HardLineBreak()) {
				out.WriteByte('\n')
			}
		case *ast.RawHTML:
			if placeholders == nil {
				placeholders = lessonTemplateTags(block, source)
			}
			if placeholders[inline] {
				out.WriteString("<placeholder>")
			}
		case *ast.AutoLink:
			out.Write(inline.Label(source))
		case *ast.Image:
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return out.String()
}

// Goldmark parses template fields like <data> as HTML. Only a matching
// end tag distinguishes them from formatting such as <data>one</data>.
// Pair tags within this block, ignoring markup in image descriptions.
func lessonTemplateTags(block ast.Node, source []byte) map[*ast.RawHTML]bool {
	unfilled := make(map[*ast.RawHTML]bool)
	open := make(map[string][]*ast.RawHTML)
	_ = ast.Walk(block, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if _, image := n.(*ast.Image); image && entering {
			return ast.WalkSkipChildren, nil
		}
		raw, ok := n.(*ast.RawHTML)
		if !ok || !entering {
			return ast.WalkContinue, nil
		}
		tags := html.NewTokenizer(bytes.NewReader(raw.Segments.Value(source)))
		kind := tags.Next()
		name := tags.Token().Data
		switch kind {
		case html.ErrorToken, html.TextToken, html.CommentToken, html.DoctypeToken:
			return ast.WalkContinue, nil
		case html.StartTagToken, html.SelfClosingTagToken:
			switch name {
			case "br", "wbr":
				return ast.WalkContinue, nil
			case "rp", "rt":
				// Ruby annotations can omit end tags inside a ruby element.
				if kind == html.StartTagToken && len(open["ruby"]) > 0 {
					return ast.WalkContinue, nil
				}
			case "a", "abbr", "b", "bdi", "bdo", "cite", "code", "data", "del", "dfn",
				"em", "i", "ins", "kbd", "mark", "q", "ruby", "s", "samp", "small",
				"span", "strong", "sub", "sup", "time", "u", "var":
				if kind == html.StartTagToken {
					open[name] = append(open[name], raw)
				}
			}
			unfilled[raw] = true
		case html.EndTagToken:
			if stack := open[name]; len(stack) > 0 {
				delete(unfilled, stack[len(stack)-1])
				open[name] = stack[:len(stack)-1]
			}
		}
		return ast.WalkContinue, nil
	})
	return unfilled
}

// lessonInlineText decodes Markdown escapes and character references in
// rendering order. An escaped ampersand must stay literal even before "lt;".
func lessonInlineText(raw []byte) string {
	if !bytes.ContainsAny(raw, "\\&") {
		return string(raw)
	}
	var rendered strings.Builder
	writer := bufio.NewWriterSize(&rendered, len(raw))
	gmhtml.DefaultWriter.Write(writer, raw)
	_ = writer.Flush() // A strings.Builder write always succeeds.
	return html.UnescapeString(rendered.String())
}

// lessonFieldAnswered reports whether a field says something, on its own line
// or in the lines that follow it up to the next field. An unfilled
// "<placeholder>" is not an answer.
func lessonFieldAnswered(value string, following []string) bool {
	// A template can wrap after a meaningful prefix or even inside the
	// placeholder itself. Validate the complete answer up to the next field.
	var answer strings.Builder
	answer.WriteString(value)
	for _, line := range following {
		if researchFieldRe.MatchString(line) || lessonFieldRe.MatchString(line) {
			break
		}
		answer.WriteByte(' ')
		answer.WriteString(strings.TrimLeft(line, " \t-*+"))
	}
	text := strings.TrimFunc(answer.String(), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) || strings.ContainsRune("*_`-+", r)
	})
	return text != "" && !lessonPlaceholderRe.MatchString(text)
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
