package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/craplens"
	"github.com/vbonnet/dear-agent/internal/gittest"
)

// writeFunc writes a package whose one function has the given complexity.
func writeFunc(t *testing.T, dir string, complexity int) {
	t.Helper()
	body := strings.Repeat("\tif x > 0 {\n\t\tx--\n\t}\n", complexity-1)
	src := fmt.Sprintf("package p\n\nfunc F(x int) {\n%s}\n", body)
	if err := os.WriteFile(filepath.Join(dir, "p.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRun(t *testing.T) {
	dir := t.TempDir()
	gittest.Run(t, dir, "init", "-q", "-b", "main")
	gittest.Run(t, dir, "config", "user.email", "test@example.invalid")
	gittest.Run(t, dir, "config", "user.name", "Test")
	writeFunc(t, dir, 15)
	gittest.Run(t, dir, "add", "-A")
	gittest.Run(t, dir, "commit", "-q", "-m", "base")

	check := func(wantCode int, want []string, args ...string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), append([]string{"-repo", dir}, args...), &stdout, &stderr)
		out, other := stdout.String(), stderr.String()
		if wantCode == exitError {
			out, other = other, out
		}
		if code != wantCode || other != "" {
			t.Errorf("run(%q) = %d, want %d, with errors on stderr and the rest on stdout; stdout:\n%s\nstderr:\n%s",
				args, code, wantCode, &stdout, &stderr)
		}
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("run(%q): no %q in:\n%s", args, w, out)
			}
		}
	}

	clean := []string{"takes no function past the complexity limit of 15"}
	check(exitOK, clean, "-base", "main")
	writeFunc(t, dir, 16)
	check(exitGrown, []string{"p.go:3: F went from complexity 15 to 16 (limit 15)", why, fix, more}, "-base", "main")
	check(exitGrown, []string{"::error file=p.go,line=3,title=Over the complexity limit::F went from"}, "-base", "main", "-github")
	check(exitOK, clean, "-base", "main", "-head", "HEAD")
	check(exitError, []string{"origin/main"})
	check(exitError, []string{`x\n::error::y`}, "-base", "x\n::error::y")
	check(exitError, []string{"flag provided but not defined"}, "-nope")
	check(exitError, []string{`unexpected argument "HEAD"`}, "-base", "main", "HEAD")
}

// A file name can look like a command, or hold a line break and then one.
func TestFileNameCannotStartACommand(t *testing.T) {
	for _, name := range []string{"::error::x.go", " ::error::x.go", "\n::error::x.go", "\r::error::x.go"} {
		if commands := commandsFor(name); len(commands) != 1 {
			t.Errorf("file %q: got commands %q, want the annotation alone", name, commands)
		}
	}
}

// commandsFor returns the lines of a report on the named file that GitHub
// Actions runs as commands. It ignores the spaces that a line starts with.
func commandsFor(file string) []string {
	var out bytes.Buffer
	report(&out, []craplens.Growth{{File: file, Line: 7, Name: "F", After: 20}}, true)
	var commands []string
	for line := range strings.Lines(strings.ReplaceAll(out.String(), "\r", "\n")) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "::") {
			commands = append(commands, line)
		}
	}
	return commands
}

func TestAnnotationEscapesTheFileName(t *testing.T) {
	commands := commandsFor("a,b:c\n::set-output name=x::y.go")
	if len(commands) != 1 {
		t.Fatalf("got commands %q, want the annotation alone", commands)
	}
	if want := "::error file=a%2Cb%3Ac%0A%3A%3Aset-output name=x%3A%3Ay.go,line=7,"; !strings.HasPrefix(commands[0], want) {
		t.Errorf("got %q, want it to start with %q", commands[0], want)
	}
	if !strings.Contains(commands[0], "F is new, with complexity 20 (limit 15)%0A%0AWhy: ") {
		t.Errorf("the message is missing: %q", commands[0])
	}
}
