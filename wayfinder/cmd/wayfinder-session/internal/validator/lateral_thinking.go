package validator

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"

	"github.com/vbonnet/dear-agent/internal/markdownvisible"
)

// Approach represents a design approach with required content
type Approach struct {
	Name         string
	Description  string
	HasPros      bool
	HasCons      bool
	HasTradeoffs bool
	Content      string
}

// validateLateralThinkingEnhanced validates approach quality and distinctness
func validateLateralThinkingEnhanced(content string, phaseName string, deliverablePath string) error {
	// Extract approaches from content
	approaches := extractApproaches(content)

	// Check minimum count
	if len(approaches) < 3 {
		return NewValidationError(
			"complete "+phaseName,
			fmt.Sprintf("Lateral Thinking requirement not met: found %d approach(es), need ≥3", len(approaches)),
			fmt.Sprintf("Add ≥%d more distinct approach(es) to %s before proceeding.\n\n"+
				"Each approach must include:\n"+
				"- Name and description\n"+
				"- Pros and cons (tradeoffs)\n"+
				"- Complexity, timeline, or risks\n\n"+
				"Example approaches: Microservices, Modular Monolith, Serverless, Event-Driven", 3-len(approaches), deliverablePath),
		)
	}

	// Validate each approach has required content
	for i, approach := range approaches {
		if !approach.HasTradeoffs {
			return NewValidationError(
				"complete "+phaseName,
				fmt.Sprintf("Approach %d (%s) missing tradeoff analysis", i+1, approach.Name),
				fmt.Sprintf("Add pros/cons or tradeoffs section to Approach %d.\n\n"+
					"Example:\n"+
					"**Pros:**\n"+
					"- Fast implementation\n"+
					"- Low complexity\n\n"+
					"**Cons:**\n"+
					"- Limited scalability\n"+
					"- Higher maintenance", i+1),
			)
		}
	}

	// Check distinctness (similarity between approaches)
	for i := 0; i < len(approaches); i++ {
		for j := i + 1; j < len(approaches); j++ {
			similarity := calculateSimilarity(approaches[i].Content, approaches[j].Content)
			if similarity > 0.8 {
				return NewValidationError(
					"complete "+phaseName,
					fmt.Sprintf("Approaches %d and %d are too similar (%.0f%% overlap)", i+1, j+1, similarity*100),
					fmt.Sprintf("Approaches must be DISTINCT alternatives, not variations.\n\n"+
						"Current approaches:\n"+
						"- %s\n"+
						"- %s\n\n"+
						"Ensure each approach represents a fundamentally different architecture or strategy.", approaches[i].Name, approaches[j].Name),
				)
			}
		}
	}

	return nil
}

// approachHeadingRe matches the text of an approach heading, "Approach A: Name".
// The name may be left to the text below it.
var approachHeadingRe = regexp.MustCompile(`(?i)^Approach\s+([A-Z]|[0-9]+)(?::?\s+(.+)|:?)$`)

// extractApproaches returns the approaches a reader of the rendered document
// sees: each level 2 or 3 heading named "Approach X", with the prose under it
// up to the next approach or the next heading of the same or a higher level.
// Sections after the last approach, such as the chosen design or the rollout,
// therefore do not count toward its tradeoffs or its similarity to the others.
//
// Fenced and indented code, HTML blocks and comments are not prose, so an
// approach inside a template or an example is not one of the alternatives.
func extractApproaches(content string) []Approach {
	source := []byte(content)
	prose := visibleProse(source)
	headings := documentHeadings(source)

	approaches := []Approach{}
	for i, heading := range headings {
		name := approachName(prose, heading)
		if name == "" {
			continue
		}
		end := len(prose)
		for _, next := range headings[i+1:] {
			if next.level <= heading.level || approachName(prose, next) != "" {
				end = next.start
				break
			}
		}
		approach := Approach{Name: name, Content: prose[heading.end:end]}
		analyzeApproachContent(&approach)
		approaches = append(approaches, approach)
	}
	return approaches
}

// approachName returns the name in an approach heading, its label when it has no
// name, or "" for any other heading.
func approachName(prose string, heading documentHeading) string {
	if heading.level != 2 && heading.level != 3 {
		return ""
	}
	// An underlined heading can wrap over several lines; it renders as one.
	rendered := strings.Join(strings.Fields(prose[heading.textStart:heading.textEnd]), " ")
	match := approachHeadingRe.FindStringSubmatch(rendered)
	if match == nil {
		return ""
	}
	if match[2] == "" {
		return match[1]
	}
	return match[2]
}

// visibleProse returns source with everything that is not visible Markdown
// prose blanked. It has the same length as source, so offsets into one hold in
// the other.
func visibleProse(source []byte) string {
	lines := markdownvisible.Lines(source)
	texts := make([]string, len(lines))
	for i, line := range lines {
		texts[i] = line.Text
	}
	return strings.Join(texts, "\n")
}

// documentHeading is one section heading, as byte offsets into its document.
// The section's body starts at end.
type documentHeading struct {
	level              int
	start, end         int
	textStart, textEnd int
}

// documentHeadings returns the document's own headings in order, ATX ("## X",
// indented by up to three spaces) and Setext (underlined). A heading inside a
// list item or a quote belongs to that block and does not divide the document.
func documentHeadings(source []byte) []documentHeading {
	var headings []documentHeading
	document := goldmark.DefaultParser().Parse(text.NewReader(source))
	for node := document.FirstChild(); node != nil; node = node.NextSibling() {
		node, ok := node.(*ast.Heading)
		if !ok {
			continue
		}
		heading := documentHeading{level: node.Level, start: node.Pos(), textStart: node.Pos(), textEnd: node.Pos()}
		if lines := node.Lines(); lines.Len() > 0 {
			heading.textStart, heading.textEnd = lines.At(0).Start, lines.At(lines.Len()-1).Stop
		}
		heading.end = nextLine(source, max(heading.start, heading.textEnd-1))
		if source[heading.start] != '#' {
			heading.end = nextLine(source, heading.end) // the Setext underline
		}
		headings = append(headings, heading)
	}
	return headings
}

// nextLine returns the offset just after the line that holds offset.
func nextLine(source []byte, offset int) int {
	if newline := bytes.IndexByte(source[offset:], '\n'); newline >= 0 {
		return offset + newline + 1
	}
	return len(source)
}

// analyzeApproachContent checks for pros/cons/tradeoffs markers.
func analyzeApproachContent(approach *Approach) {
	lowerContent := strings.ToLower(approach.Content)

	approach.HasPros = hasProsMarkers(lowerContent)
	approach.HasCons = hasConsMarkers(lowerContent)
	approach.HasTradeoffs = hasTradeoffMarkers(lowerContent, approach.HasPros, approach.HasCons)
}

// hasProsMarkers checks if content contains pros indicators.
func hasProsMarkers(lowerContent string) bool {
	return strings.Contains(lowerContent, "pros:") ||
		strings.Contains(lowerContent, "**pros") ||
		strings.Contains(lowerContent, "advantages:") ||
		strings.Contains(lowerContent, "benefits:")
}

// hasConsMarkers checks if content contains cons indicators.
func hasConsMarkers(lowerContent string) bool {
	return strings.Contains(lowerContent, "cons:") ||
		strings.Contains(lowerContent, "**cons") ||
		strings.Contains(lowerContent, "disadvantages:") ||
		strings.Contains(lowerContent, "drawbacks:") ||
		strings.Contains(lowerContent, "limitations:")
}

// hasTradeoffMarkers checks if content contains tradeoff indicators.
func hasTradeoffMarkers(lowerContent string, hasPros, hasCons bool) bool {
	return strings.Contains(lowerContent, "tradeoffs:") ||
		strings.Contains(lowerContent, "trade-offs:") ||
		(hasPros && hasCons)
}

// calculateSimilarity computes the Jaccard similarity of the distinct words in
// two approach contents: 0.0 shares no word, 1.0 uses the same words.
func calculateSimilarity(content1, content2 string) float64 {
	// Normalize content (lowercase, remove punctuation, split into words)
	words1 := normalizeAndSplit(content1)
	words2 := normalizeAndSplit(content2)

	if len(words1) == 0 && len(words2) == 0 {
		return 1.0 // Both empty = identical
	}
	if len(words1) == 0 || len(words2) == 0 {
		return 0.0 // One empty = completely different
	}

	// Jaccard similarity over the distinct words: |A ∩ B| / |A ∪ B|. Repeating
	// a word does not change either set, so the score is symmetric and in [0, 1].
	set1 := wordSet(words1)
	set2 := wordSet(words2)
	overlap := 0
	for word := range set1 {
		if set2[word] {
			overlap++
		}
	}
	union := len(set1) + len(set2) - overlap

	return float64(overlap) / float64(union)
}

// wordSet returns the distinct words of a word list.
func wordSet(words []string) map[string]bool {
	set := make(map[string]bool, len(words))
	for _, word := range words {
		set[word] = true
	}
	return set
}

// normalizeAndSplit normalizes text and splits into words
func normalizeAndSplit(text string) []string {
	// Lowercase
	text = strings.ToLower(text)

	// Remove common markdown and punctuation
	text = strings.ReplaceAll(text, "**", "")
	text = strings.ReplaceAll(text, "*", "")
	text = strings.ReplaceAll(text, "#", "")
	text = strings.ReplaceAll(text, "-", " ")
	text = strings.ReplaceAll(text, ",", " ")
	text = strings.ReplaceAll(text, ".", " ")
	text = strings.ReplaceAll(text, ":", " ")

	// Split into words
	words := strings.Fields(text)

	// Filter out very short words (likely articles/prepositions)
	var filtered []string
	for _, word := range words {
		if len(word) >= 3 {
			filtered = append(filtered, word)
		}
	}

	return filtered
}
