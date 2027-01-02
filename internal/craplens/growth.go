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
// path and no source.
type changedFile struct {
	beforePath, afterPath string
	before, after         []byte
}

// changedFiles reads both versions of each Go file that the change touched.
func changedFiles(ctx context.Context, repoDir, start, head string) ([]changedFile, error) {
	args := []string{"diff", "--name-status", "-z", "-M", "--diff-filter=ADMR", start}
	if head != "" {
		args = append(args, head)
	}
	out, err := gitOutput(ctx, repoDir, append(args, "--", "*.go")...)
	if err != nil {
		return nil, err
	}
	files, err := parseNameStatus(out)
	if err != nil {
		return nil, err
	}
	if head == "" {
		// git diff leaves out new files that nobody has added yet.
		out, err := gitOutput(ctx, repoDir, "ls-files", "--others", "--exclude-standard", "-z", "--", "*.go")
		if err != nil {
			return nil, err
		}
		for name := range strings.SplitSeq(strings.TrimSuffix(out, "\x00"), "\x00") {
			files = append(files, changedFile{afterPath: name})
		}
	}

	for i := range files {
		f := &files[i]
		if isScorableGoFile(f.beforePath) {
			if f.before, err = fileAt(ctx, repoDir, start, f.beforePath); err != nil {
				return nil, err
			}
		}
		if !isScorableGoFile(f.afterPath) {
			continue
		}
		if head == "" {
			f.after, err = os.ReadFile(filepath.Join(repoDir, filepath.FromSlash(f.afterPath)))
		} else {
			f.after, err = fileAt(ctx, repoDir, head, f.afterPath)
		}
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

// parseNameStatus reads the output of git diff --name-status -z.
func parseNameStatus(out string) ([]changedFile, error) {
	var files []changedFile
	fields := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	for len(fields) >= 2 {
		status, name := fields[0], fields[1]
		fields = fields[2:]
		f := changedFile{beforePath: name, afterPath: name}
		switch {
		case strings.HasPrefix(status, "R"):
			if len(fields) == 0 {
				return nil, fmt.Errorf("git diff named no new path for %q", name)
			}
			f.afterPath, fields = fields[0], fields[1:]
		case status == "A":
			f.beforePath = ""
		case status == "D":
			f.afterPath = ""
		}
		files = append(files, f)
	}
	return files, nil
}

// growthIn compares the versions of each package.
//
// Functions are matched by name within their package, so one can move to another
// file. A package can have several functions of one name, such as init, or a
// variant for each platform, and nothing says which one in the new version came
// from which in the old. Those with the same complexity are taken as unchanged,
// and the rest are paired from the most complex down. That way, adding,
// removing, or moving one never makes another look worse than it was.
func growthIn(files []changedFile, limit int) []Growth {
	type pkgFunc struct{ dir, name string }
	before, after := map[pkgFunc][]int{}, map[pkgFunc][]Growth{}
	for _, f := range files {
		// When a package moves, its functions are matched at the new place.
		dir := path.Dir(cmp.Or(f.afterPath, f.beforePath))
		for _, m := range measureFile(f.before) {
			key := pkgFunc{dir, m.name}
			before[key] = append(before[key], m.complexity)
		}
		for _, m := range measureFile(f.after) {
			key := pkgFunc{dir, m.name}
			after[key] = append(after[key], Growth{File: f.afterPath, Line: m.line, Name: m.name, After: m.complexity})
		}
	}

	var worse []Growth
	for key, now := range after {
		for _, g := range pairWithOld(before[key], now) {
			if g.After > limit && g.After > g.Before {
				worse = append(worse, g)
			}
		}
	}
	slices.SortFunc(worse, inFileOrder)
	return worse
}

// pairWithOld sets Before on the functions that changed, and drops the ones
// that kept their complexity.
func pairWithOld(was []int, now []Growth) []Growth {
	was = slices.Clone(was)
	now = slices.DeleteFunc(now, func(g Growth) bool {
		i := slices.Index(was, g.After)
		if i >= 0 {
			was = slices.Delete(was, i, i+1)
		}
		return i >= 0
	})
	slices.SortFunc(was, func(a, b int) int { return b - a })
	slices.SortFunc(now, func(a, b Growth) int { return cmp.Or(b.After-a.After, inFileOrder(a, b)) })
	for i := range min(len(was), len(now)) {
		now[i].Before = was[i]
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
