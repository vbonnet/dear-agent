package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/scanner"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// gitRepo reads one local clone. Every method is read-only.
type gitRepo struct {
	dir string
}

func (g gitRepo) run(ctx context.Context, args ...string) ([]byte, error) {
	full := append([]string{"-C", g.dir, "-c", "core.quotePath=false"}, args...)
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", full...)
	// In a partial clone, git would otherwise download what is missing.
	cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1")
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("git %s: %s", args[0], msg)
		}
		return nil, fmt.Errorf("git %s: %w", args[0], err)
	}
	return out, nil
}

// openRepo returns the clone that holds dir. Diff names files from the top of
// the clone and blame reads them from where it runs, so everything runs there.
func openRepo(ctx context.Context, dir string) (gitRepo, error) {
	// The way up is empty at the top, and in a bare clone, which has no top.
	up, err := gitRepo{dir: dir}.run(ctx, "rev-parse", "--show-cdup")
	if err != nil {
		return gitRepo{}, err
	}
	return gitRepo{dir: filepath.Join(dir, strings.TrimSuffix(string(up), "\n"))}, nil
}

// requireFullHistory refuses a shallow clone. Blame there credits every older
// line to the oldest commit it can see, which would invent follow-up fixes.
func (g gitRepo) requireFullHistory(ctx context.Context) error {
	out, err := g.run(ctx, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(out)) != "false" {
		return errors.New("the clone is shallow, so blame can't be trusted; fetch the full history first")
	}
	return nil
}

// change is one commit on the tracked ref's first-parent line.
type change struct {
	Commit string
	// Root is set on the first commit of the history, which replaces nothing.
	Root    bool
	At      time.Time
	Author  string
	Subject string
	// PR is the pull request the commit was squashed from, or 0.
	PR int
}

var (
	prSuffix     = regexp.MustCompile(`\(#(\d+)\)$`)
	repairPrefix = regexp.MustCompile(`^(?:(?:fix|revert)(?:\([^)]*\))?!?:|Revert ")`)
)

// isRepair reports whether the subject says the change fixes or undoes something.
func (c change) isRepair() bool { return repairPrefix.MatchString(c.Subject) }

// isBot reports whether an automated account wrote the change.
func (c change) isBot() bool { return strings.HasSuffix(c.Author, "[bot]") }

// changesSince lists the ref's commits from newest to oldest.
func (g gitRepo) changesSince(ctx context.Context, ref string, since time.Time) ([]change, error) {
	// --since would stop at the first commit older than the date, and one
	// backdated commit would then hide every merge behind it.
	out, err := g.run(ctx, "log", "--first-parent", "--no-show-signature", "--format=%H%x00%P%x00%ct%x00%an%x00%s",
		"--since-as-filter="+since.UTC().Format(time.RFC3339), "--end-of-options", ref, "--")
	if err != nil {
		return nil, err
	}
	var changes []change
	for line := range strings.Lines(string(out)) {
		fields := strings.SplitN(strings.TrimSuffix(line, "\n"), "\x00", 5)
		if len(fields) != 5 {
			return nil, fmt.Errorf("git log: unexpected line %q", line)
		}
		seconds, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("git log: commit time %q: %w", fields[2], err)
		}
		c := change{Commit: fields[0], Root: fields[1] == "", At: time.Unix(seconds, 0).UTC(), Author: fields[3], Subject: fields[4]}
		if m := prSuffix.FindStringSubmatch(c.Subject); m != nil {
			c.PR, _ = strconv.Atoi(m[1])
		}
		changes = append(changes, c)
	}
	return changes, nil
}

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+`)

// replacedLines returns, per file, the line numbers in the commit's parent that
// the commit removed or rewrote. Blank lines, comments and files that hold no
// behavior are left out, because touching them repairs nothing.
func (g gitRepo) replacedLines(ctx context.Context, commit string) (map[string][]int, error) {
	// Everything here that a clone's own settings could change is pinned.
	// Converters are off because they run commands and may cache what they
	// make as new objects.
	out, err := g.run(ctx, "diff", "--no-color", "--no-ext-diff", "--no-textconv", "--ignore-submodules=all", "--find-renames",
		"--unified=0", "--inter-hunk-context=0", "--src-prefix=a/", "--dst-prefix=b/", commit+"^", commit, "--")
	if err != nil {
		return nil, err
	}
	lines, err := parseReplacedLines(out)
	if err != nil {
		return nil, err
	}
	for path, numbers := range lines {
		if !strings.HasSuffix(path, ".go") {
			continue
		}
		source, err := g.run(ctx, "cat-file", "blob", commit+"^:"+path)
		if err != nil {
			return nil, err
		}
		code := goCodeLines(source)
		numbers = slices.DeleteFunc(numbers, func(n int) bool { return !code[n] })
		if len(numbers) == 0 {
			delete(lines, path)
			continue
		}
		lines[path] = numbers
	}
	return lines, nil
}

// goCodeLines returns the lines of a Go file that hold any part of a token, or a
// directive such as //go:build, which changes what the file does. A line on its own can't show whether it sits inside a block comment or a raw
// string, so the whole file is scanned.
func goCodeLines(source []byte) map[int]bool {
	files := token.NewFileSet()
	file := files.AddFile("", files.Base(), len(source))
	var s scanner.Scanner
	s.Init(file, source, func(token.Position, string) {}, 0)
	code := make(map[int]bool)
	number := 0
	for line := range bytes.Lines(source) {
		number++
		code[number] = bytes.HasPrefix(line, []byte("//go:"))
	}
	for {
		pos, tok, literal := s.Scan()
		if tok == token.EOF {
			return code
		}
		if tok == token.SEMICOLON && literal != ";" {
			continue // inserted by the scanner, not written in the file
		}
		// Unadjusted, because blame doesn't follow //line directives.
		first := file.PositionFor(pos, false).Line
		for n := range strings.Count(literal, "\n") + 1 {
			code[first+n] = true
		}
	}
}

// sourcePath reads the path from a "--- " line, or returns "" when the file did
// not exist before. Git quotes a path that holds a quote, backslash or control
// character.
func sourcePath(line string) (string, error) {
	path := strings.TrimSuffix(strings.TrimPrefix(line, "--- "), "\t")
	if strings.HasPrefix(path, "\"") {
		unquoted, err := strconv.Unquote(path)
		if err != nil {
			return "", fmt.Errorf("unexpected path %s in diff: %w", path, err)
		}
		path = unquoted
	}
	if path == "/dev/null" {
		return "", nil
	}
	return strings.TrimPrefix(path, "a/"), nil
}

func parseReplacedLines(diff []byte) (map[string][]int, error) {
	lines := make(map[string][]int)
	path, inHunk, next := "", false, 0
	reader := bufio.NewScanner(bytes.NewReader(diff))
	reader.Buffer(nil, 16<<20)
	for reader.Scan() {
		line := reader.Text()
		switch {
		case strings.HasPrefix(line, "diff --git "):
			path, inHunk = "", false
		case !inHunk && strings.HasPrefix(line, "--- "):
			source, err := sourcePath(line)
			if err != nil {
				return nil, err
			}
			if holdsBehavior(source) {
				path = source
			}
		case strings.HasPrefix(line, "@@ "):
			m := hunkHeader.FindStringSubmatch(line)
			if m == nil {
				return nil, fmt.Errorf("unexpected hunk header %q", line)
			}
			inHunk = true
			next, _ = strconv.Atoi(m[1])
		case inHunk && strings.HasPrefix(line, "-"):
			if path != "" && isCodeLine(path, line[1:]) {
				lines[path] = append(lines[path], next)
			}
			next++
		case inHunk && strings.HasPrefix(line, " "):
			next++
		}
	}
	return lines, reader.Err()
}

// holdsBehavior reports whether a file can carry a defect worth counting.
// Tests, prose, fixtures and dependency locks change alongside many fixes
// without having caused them. go.mod counts as a lock, because nearly all of it
// is versions, and package.json doesn't, because it also holds scripts and entry
// points.
func holdsBehavior(path string) bool {
	if path == "" {
		return false
	}
	for part := range strings.SplitSeq(path, "/") {
		switch part {
		case "test", "tests", "testdata", "vendor", "node_modules":
			return false
		}
	}
	for _, suffix := range []string{
		".md", ".txt", ".jsonl", ".feature", ".bats", "_test.go", "_steps.go", ".test.ts", ".spec.ts", "_test.sh",
		".sum", "go.mod", ".lock", ".lock.hcl", ".lock.json", "-lock.json", "-lock.yaml",
	} {
		if strings.HasSuffix(path, suffix) {
			return false
		}
	}
	return true
}

// isCodeLine reports whether a line is more than whitespace or a comment. Go
// files are checked for comments by goCodeLines instead, with the whole file.
func isCodeLine(path, line string) bool {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasSuffix(path, ".go") {
		return line != ""
	}
	if filepath.Ext(path) == ".sql" {
		return !strings.HasPrefix(line, "--")
	}
	return !strings.HasPrefix(line, "//") && !strings.HasPrefix(line, "#")
}

// indentMatters reports whether re-indenting a line of the file changes what it
// does, so that the change that re-indented it owns it.
func indentMatters(path string) bool {
	switch filepath.Ext(path) {
	case ".yml", ".yaml", ".py", ".mk":
		return true
	}
	return filepath.Base(path) == "Makefile"
}

// blameHeader matches the header that opens each run of lines from one commit in
// porcelain output. Its last field is the length of the run.
var blameHeader = regexp.MustCompile(`^([0-9a-f]{40,64}) \d+ \d+ (\d+)$`)

// lastTouchedBy counts how many of the given lines of path each commit had
// written, as the file stood just before commit.
func (g gitRepo) lastTouchedBy(ctx context.Context, commit, path string, lines []int) (map[string]int, error) {
	// The empty file name clears any list of revisions the clone ignores.
	args := []string{"blame", "--no-textconv", "--ignore-revs-file=", "--porcelain"}
	if !indentMatters(path) {
		args = append(args, "-w")
	}
	for start := 0; start < len(lines); {
		end := start
		for end+1 < len(lines) && lines[end+1] == lines[end]+1 {
			end++
		}
		args = append(args, "-L", fmt.Sprintf("%d,%d", lines[start], lines[end]))
		start = end + 1
	}
	out, err := g.run(ctx, append(args, commit+"^", "--", path)...)
	if err != nil {
		return nil, err
	}
	written := make(map[string]int)
	for line := range strings.Lines(string(out)) {
		if m := blameHeader.FindStringSubmatch(strings.TrimSuffix(line, "\n")); m != nil {
			n, _ := strconv.Atoi(m[2])
			written[m[1]] += n
		}
	}
	return written, nil
}
