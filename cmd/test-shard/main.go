// Command test-shard prints the Go packages that one CI machine tests, so the
// suite can be split over several machines that each run a different part.
//
// Usage:
//
//	test-shard -shard 1 -of 2 [-other-work 600]
//
// Every machine computes the same split from the same `go list ./...`, so each
// package lands in exactly one shard. The timings in slowPackages only balance
// the shards: a wrong or missing one makes a shard slower and never drops or
// repeats a package.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

const goListTimeout = 5 * time.Minute

func main() {
	os.Exit(run(os.Args[1:], listPackages, os.Stdout, os.Stderr))
}

func run(args []string, list func() ([]string, error), stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("test-shard", flag.ContinueOnError)
	fs.SetOutput(stderr)
	shard := fs.Int("shard", 0, "which shard to print, counting from 1")
	of := fs.Int("of", 0, "how many shards there are")
	otherWork := fs.Int("other-work", 0, "package seconds of other work the last shard also does, such as lint")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *of < 1 || *shard < 1 || *shard > *of || *otherWork < 0 || fs.NArg() > 0 {
		fmt.Fprintf(stderr, "test-shard: need 1 <= -shard <= -of, -other-work >= 0 and no other arguments (got -shard %d -of %d -other-work %d %q)\n",
			*shard, *of, *otherWork, fs.Args())
		return 2
	}

	packages, err := list()
	if err != nil {
		fmt.Fprintf(stderr, "test-shard: %v\n", err)
		return 1
	}
	mine := split(packages, *of, *otherWork)[*shard-1]
	// `go test` with no package tests only the current directory and passes, so
	// an empty shard must never look like a finished one.
	if len(mine) == 0 {
		fmt.Fprintf(stderr, "test-shard: shard %d of %d is empty (%d packages in all)\n", *shard, *of, len(packages))
		return 1
	}
	fmt.Fprintf(stderr, "test-shard: shard %d of %d has %d of %d packages\n", *shard, *of, len(mine), len(packages))
	if _, err := fmt.Fprintln(stdout, strings.Join(mine, "\n")); err != nil {
		fmt.Fprintf(stderr, "test-shard: write packages: %v\n", err)
		return 1
	}
	return 0
}

func listPackages() ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), goListTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "list", "./...")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go list ./...: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return strings.Fields(stdout.String()), nil
}
