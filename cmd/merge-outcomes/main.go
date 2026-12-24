// Command merge-outcomes reports how often merged work needed a follow-up fix.
//
// Counting merges says how much shipped, not whether it was right. A revert rate
// doesn't help here either: this repository fixes forward, so reverts are close
// to zero however much breaks. merge-outcomes instead takes each later `fix` or
// `revert` commit, blames the lines it replaced, and credits the pull requests
// that wrote them.
//
// It reads a local clone only: no network, no token, no writes. Pull requests
// from bots are left out.
//
// Usage:
//
//	merge-outcomes [--repo .] [--ref origin/main] [--window 720h] [--settle 336h] [--json]
//
// Exit codes:
//
//	0  the report was produced, whatever it says
//	2  the repository or ref could not be read
//	3  usage error
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"
)

const (
	exitOK    = 0
	exitDown  = 2
	exitUsage = 3
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], time.Now(), os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, now time.Time, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("merge-outcomes", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repo := fs.String("repo", ".", "local clone to read; it needs full history")
	ref := fs.String("ref", "origin/main", "ref whose merges are measured")
	window := fs.Duration("window", 30*24*time.Hour, "length of the period measured, and of the one it is compared with")
	settle := fs.Duration("settle", 14*24*time.Hour, "how long after a merge a fix still counts against it")
	asJSON := fs.Bool("json", false, "print JSON instead of Markdown")
	timeout := fs.Duration("timeout", 5*time.Minute, "give up after this long")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() > 0 || *window <= 0 || *settle <= 0 || *timeout <= 0 {
		fmt.Fprintln(stderr, "merge-outcomes: --window, --settle and --timeout must be positive, and there are no positional arguments")
		return exitUsage
	}

	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	report, err := buildReport(ctx, gitRepo{dir: *repo}, *ref, now.UTC(), *window, *settle)
	if err != nil {
		fmt.Fprintf(stderr, "merge-outcomes: %v\n", err)
		return exitDown
	}
	if *asJSON {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		err = encoder.Encode(report)
	} else {
		_, err = io.WriteString(stdout, report.markdown())
	}
	if err != nil {
		fmt.Fprintf(stderr, "merge-outcomes: %v\n", err)
		return exitDown
	}
	return exitOK
}
