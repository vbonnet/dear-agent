// Command complexity-growth fails when a change makes an existing function more
// complex and leaves it over the limit. It covers what gocyclo misses when
// golangci-lint reports only changed lines: an edit inside a function's body.
//
// Usage:
//
//	complexity-growth [-base <rev>] [-head <rev>] [-repo <dir>]
//
// Without -head it checks the working tree, so an agent can run it before it
// commits.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/vbonnet/dear-agent/internal/craplens"
)

const (
	exitOK    = 0
	exitGrown = 1
	exitError = 2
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
	if err := flags.Parse(args); err != nil {
		return exitError
	}

	const limit = craplens.DefaultComplexityLimit
	grown, err := craplens.FindGrowth(ctx, *repo, *base, *head, limit)
	if err != nil {
		fmt.Fprintf(stderr, "complexity-growth: %v\n", err)
		return exitError
	}
	if len(grown) == 0 {
		fmt.Fprintf(stdout, "No function grew past the complexity limit of %d.\n", limit)
		return exitOK
	}
	for _, g := range grown {
		fmt.Fprintf(stdout, "%s:%d: %s went from complexity %d to %d (limit %d)\n",
			g.File, g.Line, g.Name, g.Before, g.After, limit)
	}
	fmt.Fprint(stdout, advice)
	return exitGrown
}

// advice says what to do, because agents that see only a number tend to cut a
// function in two wherever the count drops.
const advice = `
Move one whole idea out of the function, such as a rule, a parser or a case, and
name it for what it decides. Don't split it only to lower the number. If the
function reads best as it is, put "//nolint:gocyclo // <reason>" on its func line.
`
