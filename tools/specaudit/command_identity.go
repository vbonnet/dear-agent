package main

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// authenticatedSpecauditCommand is the executable reproduction identity: the
// bin/specaudit child of the authenticated distribution root, never a PATH
// lookup, source checkout, or caller working directory.
const authenticatedSpecauditCommand = `"<distribution-root>/bin/specaudit"`
const reproducibleRepositoryPath = `"<repository-path>"`

func usage(out io.Writer) {
	fmt.Fprintln(out, "Usage:")
	fmt.Fprintln(out, "  specaudit guard (-staged | -base <revision>) [-repo <path>]")
	fmt.Fprintln(out, "  specaudit inventory -repo <path> -repository <owner/name> -revision <commit>")
	fmt.Fprintln(out, "  specaudit validate -input <report.json> -inventory <inventory.json> -repo <path>")
	fmt.Fprintln(out, "  specaudit render -input <report.json> -inventory <inventory.json> -repo <path>")
	fmt.Fprintln(out, "Inventory JSON and rendered HTML are emitted only to stdout; use an authorized shell redirection to store them.")
}

// reproductionRepositoryArgument validates the caller-supplied repository
// label and returns it quoted as exactly one POSIX shell argument.
func reproductionRepositoryArgument(repository string) (string, error) {
	if repository == "" || strings.TrimSpace(repository) != repository {
		return "", errors.New("repository label must be nonempty without surrounding whitespace")
	}
	quoted, err := quoteReproductionArgument(repository)
	if err != nil {
		return "", fmt.Errorf("quote repository label for reproduction command: %w", err)
	}
	return quoted, nil
}

func quoteReproductionArgument(value string) (string, error) {
	return syntax.Quote(value, syntax.LangPOSIX)
}
