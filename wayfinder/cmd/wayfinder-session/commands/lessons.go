package commands

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/lessons"
)

var lessonsLimit int

// LessonsCmd searches past retrospectives for lessons that bear on new work.
var LessonsCmd = &cobra.Command{
	Use:   "lessons <root> <term>...",
	Short: "Find past retrospectives that mention the terms of a new piece of work",
	Long: `Search the retrospectives under <root> for the given terms and print the
closest matches with the lines that mention them. A retrospective is a Markdown
file with "retro" in its name, or one under a retrospectives directory.

Matches are ranked by how many of the terms they mention. Quote a term to match
a phrase. The output starts with a "Searched:" line that records what was
searched, for the RESEARCH deliverable. The command only reads.

Example:
	wayfinder session lessons ~/src/engram-research rebase "merge loop" stale`,
	Args: cobra.MinimumNArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if lessonsLimit < 1 {
			return fmt.Errorf("--limit must be at least 1, got %d", lessonsLimit)
		}
		report, err := lessons.Search(args[0], args[1:])
		if err != nil {
			return err
		}
		return writeLessons(cmd.OutOrStdout(), args[0], args[1:], report, lessonsLimit)
	},
}

func init() {
	LessonsCmd.Flags().IntVar(&lessonsLimit, "limit", 5, "Most retrospectives to print")
}

func writeLessons(w io.Writer, root string, terms []string, r lessons.Report, limit int) error {
	quoted := make([]string, len(terms))
	for i, term := range terms {
		quoted[i] = fmt.Sprintf("%q", term)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Searched: %d retrospectives under %s for %s; %d matched\n",
		r.Searched, root, strings.Join(quoted, ", "), len(r.Matches))
	if r.Unreadable > 0 {
		fmt.Fprintf(&b, "Not searched: %d files or directories that could not be read or are over 1MB\n", r.Unreadable)
	}
	for i, match := range r.Matches[:min(len(r.Matches), limit)] {
		fmt.Fprintf(&b, "\n%d. %s (mentions %s)\n", i+1, match.Path, strings.Join(match.Terms, ", "))
		for _, line := range match.Excerpts {
			fmt.Fprintf(&b, "   > %s\n", line)
		}
	}
	if hidden := len(r.Matches) - limit; hidden > 0 {
		fmt.Fprintf(&b, "\n%d more matched. Add a term to narrow the search, or raise --limit.\n", hidden)
	}
	_, err := io.WriteString(w, b.String())
	return err
}
