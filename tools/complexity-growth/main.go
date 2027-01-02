// Command complexity-growth fails when a change adds a function over the
// complexity limit, takes one over it, or makes one worse that was already over
// it. It has no exceptions: a //nolint comment doesn't silence it.
//
// Usage:
//
//	complexity-growth [-base <rev>] [-head <rev>] [-repo <dir>] [-github]
//
// Without -head it checks the working tree, so an agent can run it before it
// commits. With -github it also marks each function in the pull request.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/vbonnet/dear-agent/internal/craplens"
)

const (
	exitOK    = 0
	exitGrown = 1
	exitError = 2

	limit = craplens.DefaultComplexityLimit
)

// why and fix go with every finding. An agent that sees only a number tends to
// cut a function wherever the count drops, or to write an exception.
const (
	why = `Why: a function with many branches is hard to read, test, and change safely, and
agents tend to add to it instead of around it. Functions over the limit here
went from 80 to 210 in the second half of 2026.`

	fix = `Instead:
  1. Write tests for what the function must do, and see them pass on the code as
     it is. Use property tests for rules that hold over many inputs.
  2. Move one whole idea out, such as a rule, a parser, or a case, and name it
     for what it decides. Don't split only to lower the number.
  3. Run the same tests again.`

	more = `There are no exceptions, and //nolint:gocyclo doesn't silence this check. The
evidence and an example are in tools/complexity-growth/SPEC.md.`
)

func main() {
	os.Exit(mainExitCode())
}

func mainExitCode() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return run(ctx, os.Args[1:], os.Stdout, os.Stderr)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("complexity-growth", flag.ContinueOnError)
	flags.SetOutput(stderr)
	base := flags.String("base", "origin/main", "revision to compare with, from where this work left it")
	head := flags.String("head", "", "revision to check (default: the working tree)")
	repo := flags.String("repo", "", "repository directory (default: the current directory)")
	github := flags.Bool("github", false, "also mark each function in the pull request, through GitHub Actions")
	if err := flags.Parse(args); err != nil {
		return exitError
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "complexity-growth: unexpected argument %q: name revisions with -base and -head\n", flags.Arg(0))
		return exitError
	}

	grown, err := craplens.FindGrowth(ctx, *repo, *base, *head, limit)
	if err != nil {
		fmt.Fprintf(stderr, "complexity-growth: %s\n", oneLine(err.Error()))
		return exitError
	}
	if len(grown) == 0 {
		fmt.Fprintf(stdout, "This change takes no function past the complexity limit of %d.\n", limit)
		return exitOK
	}
	report(stdout, grown, *github)
	return exitGrown
}

func report(w io.Writer, grown []craplens.Growth, github bool) {
	for _, g := range grown {
		fmt.Fprintf(w, "- %s:%d: %s\n", oneLine(g.File), g.Line, describe(g))
	}
	fmt.Fprintf(w, "\n%s\n\n%s\n\n%s\n", why, fix, more)
	if github {
		for _, g := range grown {
			fmt.Fprintln(w, annotation(g))
		}
	}
}

// oneLine keeps a file name from starting a line of its own. GitHub Actions
// reads a line that starts with "::" as a command, wherever it's printed, so
// the lines that hold a name also start with text of ours.
func oneLine(s string) string {
	return strings.NewReplacer("\r", `\r`, "\n", `\n`).Replace(s)
}

func describe(g craplens.Growth) string {
	if g.Before == 0 {
		return fmt.Sprintf("%s is new, with complexity %d (limit %d)", g.Name, g.After, limit)
	}
	return fmt.Sprintf("%s went from complexity %d to %d (limit %d)", g.Name, g.Before, g.After, limit)
}

// annotation is the GitHub Actions command that shows a finding on its line of
// the pull request. The command ends at a line break, and a file name can hold
// one, so the parts are escaped the way GitHub asks for.
func annotation(g craplens.Growth) string {
	message := strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A")
	property := strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A", ":", "%3A", ",", "%2C")
	return fmt.Sprintf("::error file=%s,line=%d,title=Over the complexity limit::%s",
		property.Replace(g.File), g.Line, message.Replace(describe(g)+"\n\n"+why+"\n\n"+fix+"\n\n"+more))
}
