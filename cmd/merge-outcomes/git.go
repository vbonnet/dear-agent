package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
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
	Commit  string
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
	out, err := g.run(ctx, "log", "--first-parent", "--format=%H%x00%ct%x00%an%x00%s",
		"--since="+since.UTC().Format(time.RFC3339), ref, "--")
	if err != nil {
		return nil, err
	}
	var changes []change
	for line := range strings.Lines(string(out)) {
		fields := strings.SplitN(strings.TrimSuffix(line, "\n"), "\x00", 4)
		if len(fields) != 4 {
			return nil, fmt.Errorf("git log: unexpected line %q", line)
		}
		seconds, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("git log: commit time %q: %w", fields[1], err)
		}
		c := change{Commit: fields[0], At: time.Unix(seconds, 0).UTC(), Author: fields[2], Subject: fields[3]}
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
	out, err := g.run(ctx, "diff", "--no-color", "--no-ext-diff", "--find-renames", "--unified=0", commit+"^", commit, "--")
	if err != nil {
		return nil, err
	}
	return parseReplacedLines(out)
}

func parseReplacedLines(diff []byte) (map[string][]int, error) {
	lines := make(map[string][]int)
	path, inHunk, next := "", false, 0
	scanner := bufio.NewScanner(bytes.NewReader(diff))
	scanner.Buffer(nil, 16<<20)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "diff --git "):
			path, inHunk = "", false
		case !inHunk && strings.HasPrefix(line, "--- "):
			path = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(line, "--- "), "a/"), "\t")
			if path == "/dev/null" || !holdsBehavior(path) {
				path = ""
			}
		case strings.HasPrefix(line, "@@ "):
			m := hunkHeader.FindStringSubmatch(line)
			if m == nil {
				return nil, fmt.Errorf("unexpected hunk header %q", line)
			}
			inHunk = true
			next, _ = strconv.Atoi(m[1])
		case inHunk && strings.HasPrefix(line, "-"):
			if path != "" && isCodeLine(line[1:]) {
				lines[path] = append(lines[path], next)
			}
			next++
		}
	}
	return lines, scanner.Err()
}

// holdsBehavior reports whether a file can carry a defect worth counting.
// Tests, prose, fixtures and dependency locks change alongside many fixes
// without having caused them.
func holdsBehavior(path string) bool {
	for part := range strings.SplitSeq(path, "/") {
		if part == "testdata" || part == "vendor" || part == "node_modules" {
			return false
		}
	}
	for _, suffix := range []string{
		".md", ".txt", ".jsonl", ".feature", ".bats", "_test.go", "_steps.go",
		".sum", "go.mod", "package.json", "package-lock.json", ".lock",
	} {
		if strings.HasSuffix(path, suffix) {
			return false
		}
	}
	return true
}

// isCodeLine reports whether a line is more than whitespace or a comment.
func isCodeLine(line string) bool {
	line = strings.TrimSpace(line)
	return line != "" && !strings.HasPrefix(line, "//") && !strings.HasPrefix(line, "#")
}

// blameHeader matches the header that opens each run of lines from one commit in
// porcelain output. Its last field is the length of the run.
var blameHeader = regexp.MustCompile(`^([0-9a-f]{40,64}) \d+ \d+ (\d+)$`)

// lastTouchedBy counts how many of the given lines of path each commit had
// written, as the file stood just before commit.
func (g gitRepo) lastTouchedBy(ctx context.Context, commit, path string, lines []int) (map[string]int, error) {
	args := []string{"blame", "-w", "--porcelain"}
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
