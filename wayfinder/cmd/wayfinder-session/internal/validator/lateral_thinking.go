package validator

import (
	"fmt"
	"regexp"
	"strings"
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

// extractApproaches parses markdown to extract approaches
func extractApproaches(content string) []Approach {
	matches := findApproachMatches(content)
	if len(matches) == 0 {
		return []Approach{}
	}

	approaches := make([]Approach, 0, len(matches))
	for i, match := range matches {
		approach := buildApproach(content, match, i, matches)
		approaches = append(approaches, approach)
	}

	return approaches
}

// findApproachMatches finds all approach headers in the content.
func findApproachMatches(content string) [][]int {
	approachPattern := regexp.MustCompile(`(?mi)^#{2,3}\s+Approach\s+([A-Z]|[0-9]+):?\s+(.+)$`)
	return approachPattern.FindAllStringSubmatchIndex(content, -1)
}

// buildApproach constructs an Approach from a regex match.
func buildApproach(content string, match []int, index int, allMatches [][]int) Approach {
	approachName := extractApproachName(content, match)
	approachContent := extractApproachContent(content, index, allMatches)

	approach := Approach{
		Name:         approachName,
		Content:      approachContent,
		HasPros:      false,
		HasCons:      false,
		HasTradeoffs: false,
	}

	analyzeApproachContent(&approach)
	return approach
}

// extractApproachName extracts the approach name from a regex match.
func extractApproachName(content string, match []int) string {
	// match[4] = group 2 start (name), match[5] = group 2 end
	return strings.TrimSpace(content[match[4]:match[5]])
}

// extractApproachContent returns an approach's body: the text after its
// heading up to the next approach heading or the next heading of the same or a
// higher level (fewer or equal '#'), whichever comes first, or the end of the
// document. Sections after the last approach, such as the chosen design or the
// rollout, therefore do not count toward that approach's tradeoffs or its
// similarity to the others.
func extractApproachContent(content string, index int, allMatches [][]int) string {
	match := allMatches[index]
	startIdx := match[1]
	endIdx := len(content)

	if index+1 < len(allMatches) {
		endIdx = allMatches[index+1][0]
	}

	level := len(content[match[0]:]) - len(strings.TrimLeft(content[match[0]:], "#"))
	return content[startIdx:sectionEnd(content, startIdx, endIdx, level)]
}

// sectionEnd returns the offset of the first heading in content[start:limit]
// whose level is level or higher, or limit when there is none. Lines inside
// fenced code blocks are never headings, so a shell comment such as
// "# backfill the index" in an example does not end the section.
func sectionEnd(content string, start, limit, level int) int {
	fence := ""
	offset := start
	for line := range strings.SplitAfterSeq(content[start:limit], "\n") {
		text := strings.TrimSuffix(line, "\n")
		if m := fenceRe.FindStringSubmatch(text); m != nil {
			switch {
			case fence == "":
				fence = m[1]
			case closesFence(fence, m[1], m[2]):
				fence = ""
			}
		} else if fence == "" {
			if m := anyHeadingRe.FindStringSubmatch(text); m != nil && len(m[1]) <= level {
				return offset
			}
		}
		offset += len(line)
	}
	return limit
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
