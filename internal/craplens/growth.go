package craplens

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// DefaultComplexityLimit is gocyclo's min-complexity in .golangci.yml. A test
// fails when the two differ.
const DefaultComplexityLimit = 15

// Growth is an existing function that a change made more complex, and that is
// over the limit afterwards.
//
// golangci-lint can't report it. gocyclo puts its finding on the line with
// "func", new-from-merge-base keeps only findings on changed lines, and an edit
// inside the body leaves that line alone.
type Growth struct {
	File   string
	Line   int
	Name   string
	Before int
	After  int
}

// FindGrowth compares each changed Go file with the same file where the work
// left base, and returns the functions that grew past limit, or that were over
// it and grew again.
//
// An empty head compares the working tree, so an agent sees its uncommitted
// work. A function that base doesn't have is left out, because gocyclo reports
// a new function. So is one with a //nolint:gocyclo, which already carries a
// written reason.
func FindGrowth(ctx context.Context, repoDir, base, head string, limit int) ([]Growth, error) {
	if base == "" {
		return nil, errors.New("a base revision is required")
	}
	against := head
	if against == "" {
		against = "HEAD"
	}
	start, err := gitOutput(ctx, repoDir, "merge-base", base, against)
	if err != nil {
		return nil, err
	}
	start = strings.TrimSpace(start)
	pairs, err := modifiedGoFiles(ctx, repoDir, start, head)
	if err != nil {
		return nil, err
	}

	var out []Growth
	for _, p := range pairs {
		found, err := growthInFile(ctx, repoDir, start, head, p, limit)
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].Line < out[j].Line
	})
	return out, nil
}

// filePair is one modified file's path before and after the change.
type filePair struct{ before, after string }

// modifiedGoFiles lists the files that exist on both sides, following renames.
func modifiedGoFiles(ctx context.Context, repoDir, start, head string) ([]filePair, error) {
	args := []string{"diff", "--name-status", "-z", "-M", "--diff-filter=MR", start}
	if head != "" {
		args = append(args, head)
	}
	out, err := gitOutput(ctx, repoDir, append(args, "--", "*.go")...)
	if err != nil {
		return nil, err
	}
	var pairs []filePair
	fields := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	for len(fields) >= 2 {
		p, rest := filePair{fields[1], fields[1]}, fields[2:]
		if strings.HasPrefix(fields[0], "R") {
			if len(rest) == 0 {
				return nil, fmt.Errorf("git diff named no new path for %q", fields[1])
			}
			p.after, rest = rest[0], rest[1:]
		}
		if isScorableGoFile(p.after) {
			pairs = append(pairs, p)
		}
		fields = rest
	}
	return pairs, nil
}

func growthInFile(ctx context.Context, repoDir, start, head string, p filePair, limit int) ([]Growth, error) {
	oldSrc, err := fileAt(ctx, repoDir, start, p.before)
	if err != nil {
		return nil, err
	}
	var newSrc []byte
	if head == "" {
		newSrc, err = os.ReadFile(filepath.Join(repoDir, filepath.FromSlash(p.after)))
	} else {
		newSrc, err = fileAt(ctx, repoDir, head, p.after)
	}
	if err != nil {
		return nil, err
	}

	grown := growthBetween(oldSrc, newSrc, limit)
	for i := range grown {
		grown[i].File = p.after
	}
	return grown, nil
}

// growthBetween compares two versions of one file.
//
// A file can declare several init or _ functions, and nothing says which one in
// the new version came from which in the old. They are paired from the most
// complex down, so adding, removing, or moving one never makes another look
// worse than it was.
func growthBetween(oldSrc, newSrc []byte, limit int) []Growth {
	before, after := measureFile(oldSrc), measureFile(newSrc)
	var out []Growth
	for _, name := range slices.Sorted(maps.Keys(after)) {
		for i, f := range after[name] {
			if i >= len(before[name]) {
				break // new functions, which gocyclo reports
			}
			was := before[name][i].complexity
			if f.excused || f.complexity <= limit || f.complexity <= was {
				continue
			}
			out = append(out, Growth{Line: f.line, Name: name, Before: was, After: f.complexity})
		}
	}
	return out
}

// measured is one function of a file.
type measured struct {
	line       int
	complexity int
	excused    bool
}

// measureFile returns the functions of a file that gocyclo would measure, by
// name and from the most complex down. A file that doesn't parse, or that a
// generator owns, has none: the build owns syntax errors, and nobody edits
// generated code by hand.
func measureFile(src []byte) map[string][]measured {
	if isGeneratedSource(src) {
		return nil
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, "", src, parser.SkipObjectResolution|parser.ParseComments)
	if err != nil {
		return nil
	}
	excused := excusedLines(fset, parsed)

	out := map[string][]measured{}
	for _, decl := range parsed.Decls {
		for _, fn := range gocycloFuncs(decl) {
			line := fset.PositionFor(fn.node.Pos(), false).Line
			out[fn.name] = append(out[fn.name], measured{
				line:       line,
				complexity: complexity(fn.node),
				excused:    overlaps(excused, line, line),
			})
		}
	}
	for _, same := range out {
		slices.SortStableFunc(same, func(a, b measured) int { return b.complexity - a.complexity })
	}
	return out
}

// gocycloFuncs returns the functions in a declaration that gocyclo reports on:
// a declared function, or a literal that is a variable's whole value.
// declaredFuncs also finds literals nested deeper, which gocyclo never reports.
func gocycloFuncs(decl ast.Decl) []candidate {
	if d, ok := decl.(*ast.FuncDecl); ok && d.Body != nil {
		return []candidate{{name: funcName(d), node: d}}
	}
	gd, ok := decl.(*ast.GenDecl)
	if !ok {
		return nil
	}
	var out []candidate
	for _, spec := range gd.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for i, value := range vs.Values {
			if lit, ok := value.(*ast.FuncLit); ok && i < len(vs.Names) {
				out = append(out, candidate{name: vs.Names[i].Name, node: lit})
			}
		}
	}
	return out
}

// excusesComplexity matches the nolint comments that silence gocyclo, with the
// pattern that golangci-lint uses. Without a colon, the comment silences every
// linter, whatever follows.
var excusesComplexity = regexp.MustCompile(`^[/ ]*nolint( |$|:\s*([\w-]+\s*,\s*)*(?i:gocyclo|all)\b)`)

// excusedLines returns the lines on which a function may exceed the limit, by
// the same rule as golangci-lint. A directive covers the lines of its comment.
// When a declaration, or any other piece of code, starts right below the comment
// and at the same indentation, the directive covers all of it.
func excusedLines(fset *token.FileSet, parsed *ast.File) []lineRange {
	type directive struct {
		lineRange
		col int
	}
	var directives []directive
	var out []lineRange
	for _, group := range parsed.Comments {
		for _, c := range group.List {
			if excusesComplexity.MatchString(c.Text) {
				at := fset.PositionFor(group.Pos(), false)
				lines := lineRange{start: at.Line, end: fset.PositionFor(group.End(), false).Line}
				directives = append(directives, directive{lines, at.Column})
				out = append(out, lines)
			}
		}
	}
	ast.Inspect(parsed, func(n ast.Node) bool {
		if n == nil || len(directives) == 0 {
			return false
		}
		at := fset.PositionFor(n.Pos(), false)
		for _, d := range directives {
			if d.end == at.Line-1 && d.col == at.Column {
				out = append(out, lineRange{start: d.start, end: fset.PositionFor(n.End(), false).Line})
			}
		}
		return true
	})
	return out
}

func gitOutput(ctx context.Context, repoDir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, diffTimeout)
	defer cancel()
	if repoDir != "" {
		args = append([]string{"-C", repoDir}, args...)
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s failed: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}
