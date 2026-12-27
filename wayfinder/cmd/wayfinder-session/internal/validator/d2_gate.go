package validator

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/vbonnet/dear-agent/internal/markdownvisible"
)

const (
	maxFileSizeBytes = 1048576 // 1MB
	minWordCount     = 200
)

// validateResearchContent checks RESEARCH-existing-solutions.md for required content before allowing DESIGN start.
// Returns ValidationError if RESEARCH is missing, incomplete, or invalid.
// Returns nil if RESEARCH is valid.
func validateResearchContent(projectDir string) error {
	return validateResearchContentFor(projectDir, "start DESIGN")
}

// validateResearchContentFor runs the RESEARCH content checks and labels any
// failure with op, so the same checks can gate RESEARCH completion and the
// start of DESIGN.
func validateResearchContentFor(projectDir, op string) error {
	// Build RESEARCH file path
	researchPath := filepath.Join(projectDir, "RESEARCH-existing-solutions.md")

	// Check file size before reading (security: prevent OOM)
	if err := validateFileSize(researchPath, op); err != nil {
		return err
	}

	// Read RESEARCH file
	data, err := os.ReadFile(researchPath)
	if err != nil {
		if os.IsNotExist(err) {
			return NewValidationError(
				op,
				"RESEARCH-existing-solutions.md does not exist",
				"Complete RESEARCH phase with overlap analysis before DESIGN",
			)
		}
		return NewValidationError(
			op,
			fmt.Sprintf("failed to read RESEARCH file: %v", err),
			"Check file permissions and try again",
		)
	}

	// Templates often include sample percentages and headings in comments
	// or code blocks. Keep line breaks so examples cannot join adjacent prose.
	var visible strings.Builder
	visible.Grow(len(data))
	for _, line := range markdownvisible.Lines(data) {
		visible.WriteString(line.Text)
		visible.WriteByte('\n')
	}
	content := visible.String()

	// Extract and validate overlap percentage
	overlap, err := extractOverlapPercentage(content)
	if errors.Is(err, errOverlapOutOfRange) {
		return NewValidationError(
			op,
			fmt.Sprintf("RESEARCH overlap assessment is invalid: %v", err),
			"Set 'Overlap: X%' in RESEARCH-existing-solutions.md to a value from 0% to 100%",
		)
	}
	if err != nil {
		return NewValidationError(
			op,
			"RESEARCH missing overlap assessment",
			"Add 'Overlap: X%' field to RESEARCH-existing-solutions.md (even if 0% for greenfield)",
		)
	}

	// If overlap < 100%, require search methodology
	if overlap < 100 && !hasSearchMethodology(content) {
		return NewValidationError(
			op,
			"RESEARCH missing search methodology heading (required for overlap < 100%)",
			"Add a '## Search methodology' heading with a section documenting how search was conducted",
		)
	}

	// Check minimum word count
	if err := validateWordCount(content, op); err != nil {
		return err
	}

	return nil
}

// errOverlapOutOfRange marks an overlap field that parsed as a number but
// cannot be a percentage of reuse.
var errOverlapOutOfRange = errors.New("overlap percentage out of range")

// overlapPattern matches "Overlap: X%" with optional markdown bold stars.
var overlapPattern = regexp.MustCompile(`\*?\*?Overlap:\*?\*?[ \t]*(-?\d+)%`)

// extractOverlapPercentage parses "Overlap: X%" field from RESEARCH content.
// Returns the percentage as integer, or error if not found/malformed.
// A value outside 0-100% wraps errOverlapOutOfRange.
// Handles markdown formatting like **Overlap:** or plain Overlap:
func extractOverlapPercentage(content string) (int, error) {
	matches := overlapPattern.FindStringSubmatch(content)

	if len(matches) < 2 {
		return 0, fmt.Errorf("overlap percentage not found (expected 'Overlap: X%%' format)")
	}

	percentage, err := strconv.Atoi(matches[1])
	if err != nil {
		return 0, fmt.Errorf("%w: %s%% is not a valid percentage", errOverlapOutOfRange, matches[1])
	}
	if percentage < 0 || percentage > 100 {
		return 0, fmt.Errorf("%w: %d%% is outside 0-100%%", errOverlapOutOfRange, percentage)
	}

	return percentage, nil
}

// searchMethodologyHeading matches a Markdown heading whose text starts with
// "Search methodology", case-insensitively: an ATX heading of any level
// ("## Search Methodology", optionally bold) or a setext heading underlined
// with = or -. A mention inside prose does not match.
var searchMethodologyHeading = regexp.MustCompile(
	`(?im)^ {0,3}(?:#{1,6}[ \t]+\**search methodology\b|\**search methodology\b.*\r?\n {0,3}(?:=+|-+)[ \t]*\r?$)`,
)

// hasSearchMethodology reports whether RESEARCH content has a search
// methodology section, identified by its Markdown heading.
func hasSearchMethodology(content string) bool {
	return searchMethodologyHeading.MatchString(content)
}

// validateWordCount checks if RESEARCH content meets minimum word count requirement.
// Returns ValidationError if too short, nil otherwise.
func validateWordCount(content, op string) error {
	// Count words using Fields (splits on whitespace)
	words := strings.Fields(content)
	wordCount := len(words)

	if wordCount < minWordCount {
		return NewValidationError(
			op,
			fmt.Sprintf("RESEARCH file too short (%d words < %d minimum)", wordCount, minWordCount),
			"Expand RESEARCH analysis with search details, findings, and reuse opportunities",
		)
	}

	return nil
}

// validateFileSize checks if RESEARCH file size is within acceptable limits.
// Returns ValidationError if file is too large or missing, nil otherwise.
func validateFileSize(filePath, op string) error {
	info, err := os.Stat(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return NewValidationError(
				op,
				"RESEARCH-existing-solutions.md does not exist",
				"Complete RESEARCH phase with overlap analysis before DESIGN",
			)
		}
		return NewValidationError(
			op,
			fmt.Sprintf("failed to check RESEARCH file: %v", err),
			"Check file permissions and try again",
		)
	}

	if info.Size() > maxFileSizeBytes {
		sizeMB := float64(info.Size()) / 1048576.0
		return NewValidationError(
			op,
			fmt.Sprintf("RESEARCH file too large (%.1fMB > 1MB limit)", sizeMB),
			"Reduce RESEARCH file size by removing large code examples or unnecessary content",
		)
	}

	return nil
}
