package reflection

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/leanovate/gopter"
	"github.com/leanovate/gopter/gen"
	"github.com/leanovate/gopter/prop"
)

// olderRetro writes a retro in the older format one line at a time, and keeps
// what a reader of that line should learn from it. Comparing the parser with it
// checks every mix and order of lines, not only the layouts someone thought of.
type olderRetro struct {
	lines          []string
	part           string // "audit", "retro", or ""
	title, date    string
	severity       string
	causes, fixes  []string
	statementsMade int
}

// statement returns text that no other line uses, so a repeat is never merged.
func (r *olderRetro) statement() string {
	r.statementsMade++
	return fmt.Sprintf("the worker lost its lease %d times", r.statementsMade)
}

var olderRetroLines = []func(*olderRetro) string{
	func(r *olderRetro) string { r.part = "audit"; return "## Audit" },
	func(r *olderRetro) string { r.part = "audit"; return "### Audit: what we found" },
	func(r *olderRetro) string { r.part = "retro"; return "## Retro" },
	func(r *olderRetro) string { r.part = ""; return "## Timeline" },
	func(r *olderRetro) string { return r.bullet("- ") },
	func(r *olderRetro) string { return r.bullet("  * ") },
	func(r *olderRetro) string { return r.cause("**Root cause:** ") },
	func(r *olderRetro) string { return r.cause("- **Root cause (one line):** ") },
	// A heading that says "root cause" states one, and ends the part.
	func(r *olderRetro) string {
		r.part = ""
		s := "Root cause: " + r.statement()
		r.causes = append(r.causes, s)
		return "### " + s
	},
	func(r *olderRetro) string { r.title = r.statement(); return "# " + r.title },
	func(r *olderRetro) string { r.severity = r.nextSeverity(); return "- **Severity:** " + r.severity },
	func(r *olderRetro) string { r.date = "2026-06-17"; return "- **Date:** 2026-06-17" },
	func(r *olderRetro) string { r.date = "2026-07-02"; return "- **Date:** 2026-07-02" },
	// A label with nothing after it isn't a cause, whatever part it's in.
	func(r *olderRetro) string { r.part = ""; return "### Root cause" },
	func(*olderRetro) string { return "- **Root cause:**" },
	// These say nothing that the lenses can use.
	func(*olderRetro) string { return "" },
	func(*olderRetro) string { return "Prose about what the worker did that night." },
	func(*olderRetro) string { return "- too short" },
	func(*olderRetro) string { return "- | a table row | in a bullet |" },
}

func (r *olderRetro) bullet(mark string) string {
	s := r.statement()
	switch r.part {
	case "audit":
		r.causes = append(r.causes, s)
	case "retro":
		r.fixes = append(r.fixes, s)
	}
	return mark + s
}

func (r *olderRetro) cause(mark string) string {
	s := r.statement()
	r.causes = append(r.causes, s)
	return mark + s
}

func (r *olderRetro) nextSeverity() string {
	r.statementsMade++
	return fmt.Sprintf("P%d", r.statementsMade%4)
}

func TestParseOlderRetroProperties(t *testing.T) {
	params := gopter.DefaultTestParameters()
	params.MinSuccessfulTests = 2000
	properties := gopter.NewProperties(params)

	properties.Property("ERF-09: each line gives the lenses what it says, in any order", prop.ForAll(
		func(kinds []int) string {
			want := &olderRetro{title: "2026-06-17-lost-leases"}
			for _, k := range kinds {
				want.lines = append(want.lines, olderRetroLines[k](want))
			}
			got := ParseRetroArtifact("/retros/2026-06-17-lost-leases.md", strings.Join(want.lines, "\n"))
			switch {
			case got.Title != want.title || got.Date != want.date || got.Severity != want.severity:
				return fmt.Sprintf("metadata = %q %q %q, want %q %q %q",
					got.Title, got.Date, got.Severity, want.title, want.date, want.severity)
			case !slices.Equal(got.RootCauses, want.causes):
				return fmt.Sprintf("causes = %q, want %q", got.RootCauses, want.causes)
			case !slices.Equal(got.Remediations, want.fixes):
				return fmt.Sprintf("remediations = %q, want %q", got.Remediations, want.fixes)
			}
			return ""
		}, gen.SliceOf(gen.IntRange(0, len(olderRetroLines)-1))))

	properties.TestingRun(t)
}

// A statement that a retro makes twice counts once, or a wordy retro would look
// like a recurring problem.
func TestParseOlderRetroCountsARepeatedStatementOnce(t *testing.T) {
	const s = "the worker lost its lease overnight"
	got := ParseRetroArtifact("/retros/a.md", strings.Join([]string{
		"**Root cause:** " + s, "## Audit", "- " + s, "## Retro", "- " + s, "- " + s,
	}, "\n"))
	if !slices.Equal(got.RootCauses, []string{s}) || !slices.Equal(got.Remediations, []string{s}) {
		t.Errorf("causes = %q, remediations = %q", got.RootCauses, got.Remediations)
	}
}
