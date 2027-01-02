package craplens

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// DefaultComplexityLimit is gocyclo's min-complexity in .golangci.yml. A test
// fails when the two differ.
const DefaultComplexityLimit = 15

// Growth is a function that a change made more complex, or added, and that is
// over the limit afterwards.
//
// golangci-lint misses most of these. gocyclo puts its finding on the line with
// "func", new-from-merge-base keeps only findings on changed lines, and an edit
// inside the body leaves that line alone. A //nolint:gocyclo hides the rest.
type Growth struct {
	File   string
	Line   int
	Name   string
	Before int // 0 for a function that the base doesn't have
	After  int
}

// FindGrowth compares the Go files that a change touched with their versions
// where the work left base. It returns the functions that the change added over
// the limit, took over it, or made worse when they were already over it.
//
// There are no exceptions: a //nolint comment doesn't silence it. A function
// that was over the limit before, and that the change didn't make worse, isn't
// reported, and moving it to another file of its package doesn't count as adding
// it.
//
// An empty head compares the working tree, so an agent sees its uncommitted
// work.
func FindGrowth(ctx context.Context, repoDir, base, head string, limit int) ([]Growth, error) {
	if base == "" {
		return nil, errors.New("a base revision is required")
	}
	root, err := gitOutput(ctx, repoDir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	root = strings.TrimSuffix(root, "\n")
	start, err := gitOutput(ctx, root, "merge-base", base, cmp.Or(head, "HEAD"))
	if err != nil {
		return nil, err
	}
	files, err := changedFiles(ctx, root, strings.TrimSpace(start), head)
	if err != nil {
		return nil, err
	}
	return growthIn(files, limit), nil
}

// changedFile is a file before and after the change. A missing version has no
// source. A file that moved is two of these, one removed and one added.
type changedFile struct {
	path          string
	before, after []byte
}

// changedFiles reads both versions of each Go file that the change touched.
func changedFiles(ctx context.Context, repoDir, start, head string) ([]changedFile, error) {
	args := []string{"diff", "--name-status", "-z", "--no-renames", "--diff-filter=ADM", start}
	if head != "" {
		args = append(args, head)
	}
	out, err := gitOutput(ctx, repoDir, append(args, "--", "*.go")...)
	if err != nil {
		return nil, err
	}
	files := splitNUL(out)
	if head == "" {
		// git diff leaves out new files that nobody has added yet.
		out, err := gitOutput(ctx, repoDir, "ls-files", "--others", "--exclude-standard", "-z", "--", "*.go")
		if err != nil {
			return nil, err
		}
		for _, name := range splitNUL(out) {
			files = append(files, "A", name)
		}
	}

	var changed []changedFile
	for entry := range slices.Chunk(files, 2) {
		status, f := entry[0], changedFile{path: entry[len(entry)-1]}
		if !isScorableGoFile(f.path) {
			continue
		}
		if status != "A" {
			if f.before, err = fileAt(ctx, repoDir, start, f.path); err != nil {
				return nil, err
			}
		}
		if status != "D" {
			if f.after, err = currentFile(ctx, repoDir, head, f.path); err != nil {
				return nil, err
			}
		}
		changed = append(changed, f)
	}
	return changed, nil
}

// splitNUL reads the output of a git command that was given -z.
func splitNUL(out string) []string {
	return strings.FieldsFunc(out, func(r rune) bool { return r == 0 })
}

// currentFile reads a file at head, or from the working tree without one.
func currentFile(ctx context.Context, repoDir, head, name string) ([]byte, error) {
	if head == "" {
		return os.ReadFile(filepath.Join(repoDir, filepath.FromSlash(name)))
	}
	return fileAt(ctx, repoDir, head, name)
}

// growthIn returns the functions that a change left over the limit and more
// complex than they were.
func growthIn(files []changedFile, limit int) []Growth {
	var worse []Growth
	for _, g := range matchVersions(files) {
		if g.After > limit && g.After > g.Before {
			worse = append(worse, g)
		}
	}
	slices.SortFunc(worse, inFileOrder)
	return worse
}

// function is what identifies a function across versions.
type function struct {
	dir, name  string
	complexity int
}

// matchVersions returns the functions in the new version of each file, with the
// complexity that each had before.
//
// A function is compared with the one of its name in the same package. Only if
// the package has none left is it compared with one that another package lost,
// because files move between packages.
//
// Nothing says which new function came from which old one when several share a
// name, as init does, or variants for each platform. Those with the same
// complexity are taken as unchanged, and the rest are paired from the most
// complex down. That way, adding or removing one never makes another look worse
// than it was. The price is a variant that grows while a larger one in its
// package shrinks: it goes unreported, though the package's largest is then no
// more complex than before.
func matchVersions(files []changedFile) []Growth {
	var old []function
	var now []Growth
	for _, f := range files {
		for _, m := range measureFile(f.before) {
			old = append(old, function{path.Dir(f.path), m.name, m.complexity})
		}
		for _, m := range measureFile(f.after) {
			now = append(now, Growth{File: f.path, Line: m.line, Name: m.name, After: m.complexity})
		}
	}
	slices.SortStableFunc(old, func(a, b function) int { return b.complexity - a.complexity })
	slices.SortFunc(now, func(a, b Growth) int { return cmp.Or(b.After-a.After, inFileOrder(a, b)) })

	matchedOld, matchedNow := make([]bool, len(old)), make([]bool, len(now))
	for _, key := range []func(function) function{
		func(f function) function { return f },
		func(f function) function { return function{dir: f.dir, name: f.name} },
		func(f function) function { return function{name: f.name, complexity: f.complexity} },
		func(f function) function { return function{name: f.name} },
	} {
		waiting := map[function][]int{}
		for i, f := range old {
			if !matchedOld[i] {
				waiting[key(f)] = append(waiting[key(f)], i)
			}
		}
		for i, g := range now {
			k := key(function{path.Dir(g.File), g.Name, g.After})
			if matchedNow[i] || len(waiting[k]) == 0 {
				continue
			}
			first := waiting[k][0]
			waiting[k] = waiting[k][1:]
			now[i].Before = old[first].complexity
			matchedOld[first], matchedNow[i] = true, true
		}
	}
	return now
}

func inFileOrder(a, b Growth) int {
	return cmp.Or(strings.Compare(a.File, b.File), a.Line-b.Line)
}

// measured is one function of a file.
type measured struct {
	name             string
	line, complexity int
}

// measureFile returns the functions of a file that gocyclo would measure. A
// file that doesn't parse, or that a generator owns, has none: the build owns
// syntax errors, and nobody edits generated code by hand.
func measureFile(src []byte) []measured {
	if isGeneratedSource(src) {
		return nil
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, "", src, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	var out []measured
	for _, decl := range parsed.Decls {
		for _, fn := range gocycloFuncs(decl) {
			out = append(out, measured{fn.name, fset.PositionFor(fn.node.Pos(), false).Line, complexity(fn.node)})
		}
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
