package tmux

import (
	"slices"
	"strings"
	"testing"

	"github.com/leanovate/gopter"
	"github.com/leanovate/gopter/gen"
	"github.com/leanovate/gopter/prop"
)

// AGM types into a pane that this check calls ready. A wrong yes sends a prompt
// to a shell, or joins it to a draft that the person hasn't sent. These tests
// build panes from the pieces that Codex draws, and check TMUX-34 and TMUX-49
// in every mix of them.

const (
	codexHeader = "\x1b[2m│ >_ \x1b[0;1mOpenAI Codex\x1b[0;2m (v0.145.0) │\x1b[0m"
	codexHint   = "│ model: gpt-5.5 high   /model to change │"
	codexBottom = "╰────────────────────────────────────────╯"
	codexFooter = "  gpt-5.5 high · ~/src/project"
)

// What can stand in the composer, and whether the composer is then empty.
var codexComposers = map[string]bool{
	"›":    true,
	"  » ": true,
	"\x1b[1m›\x1b[0m \x1b[2mRun /review on my changes\x1b[0m":   true,
	"\x1b[1m»\x1b[0m \x1b[90mRun /review on my changes\x1b[0m":  true,
	"› Run /review on my changes":                               false,
	"\x1b[1m›\x1b[0m Review \x1b[2mthis\x1b[0m":                 false,
	"\x1b[1m›\x1b[0m \x1b[2m[Pasted Content 2172 chars]\x1b[0m": false,
	"• Working (3s • esc to interrupt)":                         false,
	"› 1. Yes, continue":                                        false,
}

func genComposer() gopter.Gen {
	var lines []any
	for line := range codexComposers {
		lines = append(lines, line)
	}
	slices.SortFunc(lines, func(a, b any) int { return strings.Compare(a.(string), b.(string)) })
	return gen.OneConstOf(lines...)
}

// genHistory is scrollback: old composers, footers, headers, and output.
func genHistory() gopter.Gen {
	return gen.SliceOf(gen.OneConstOf(
		codexHeader, codexHint, codexBottom, codexFooter, "›", "› An earlier question",
		"• Working (3s • esc to interrupt)", "", "The build passed.", "user@host:~$ codex -m 'gpt-5.5'",
	)).Map(func(lines []string) string { return strings.Join(append(lines, "Done."), "\n") })
}

func TestCodexComposerReadyProperties(t *testing.T) {
	params := gopter.DefaultTestParameters()
	params.MinSuccessfulTests = 3000
	params.MaxSize = 12
	properties := gopter.NewProperties(params)
	pane := func(lines ...string) string { return strings.Join(lines, "\n") }
	blanks := gen.IntRange(0, 2).Map(func(n int) string { return strings.Repeat("\n", n) })

	properties.Property("after a turn, only an empty composer within three lines of the footer is ready", prop.ForAll(
		func(history, composer string, gap int, trailing string) bool {
			ready := IsCodexComposerReady(pane(history, composer+strings.Repeat("\n", gap), codexFooter+trailing))
			return ready == (codexComposers[composer] && gap < 3)
		}, genHistory(), genComposer(), gen.IntRange(0, 5), blanks))

	properties.Property("a footer with no composer above it isn't ready", prop.ForAll(
		func(above, trailing string) bool {
			return !IsCodexComposerReady(above + codexFooter + trailing)
		}, blanks, blanks))

	properties.Property("before the first turn, only an empty composer under the welcome box is ready", prop.ForAll(
		func(history, composer, gap, trailing string) bool {
			return IsCodexComposerReady(pane(history, codexHeader, codexHint, codexBottom+gap, composer+trailing)) == codexComposers[composer]
		}, genHistory(), genComposer(), blanks, blanks))

	properties.Property("a ready pane stops being ready once anything else is printed", prop.ForAll(
		func(history, after string, welcome bool) bool {
			ready := pane(history, "›", codexFooter)
			if welcome {
				ready = pane(history, codexHeader, codexHint, codexBottom, "›")
			}
			return IsCodexComposerReady(ready) && !IsCodexComposerReady(pane(ready, after))
		}, genHistory(), gen.OneConstOf("user@host:~$", "Goodbye.", "• Working (3s • esc to interrupt)", "› one more thing"), gen.Bool()))

	properties.Property("the box needs its header and its hint close together", prop.ForAll(
		func(between int) bool {
			lines := append([]string{codexHeader}, slices.Repeat([]string{"│ tip │"}, between)...)
			return IsCodexComposerReady(pane(append(lines, codexHint, codexBottom, "›")...)) == (between < 4) &&
				!IsCodexComposerReady(pane(codexHeader, codexBottom, "›")) &&
				!IsCodexComposerReady(pane(codexHint, codexBottom, "›"))
		}, gen.IntRange(0, 8)))

	properties.TestingRun(t)
}
