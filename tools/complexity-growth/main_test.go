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
		out := stdout.String() + stderr.String()
		if code != wantCode {
			t.Errorf("run(%q) = %d, want %d; output:\n%s", args, code, wantCode, out)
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
	check(exitError, []string{"flag provided but not defined"}, "-nope")
	check(exitError, []string{`unexpected argument "HEAD"`}, "-base", "main", "HEAD")
}

// A file name can hold a line break, which would start a command of its own.
func TestAnnotationStaysOneCommand(t *testing.T) {
	got := annotation(craplens.Growth{File: "a,b:c\n::set-output name=x::y.go", Line: 7, Name: "F", After: 20})
	if strings.ContainsAny(got, "\r\n") {
		t.Errorf("the annotation spans lines: %q", got)
	}
	if want := "::error file=a%2Cb%3Ac%0A%3A%3Aset-output name=x%3A%3Ay.go,line=7,"; !strings.HasPrefix(got, want) {
		t.Errorf("got %q, want it to start with %q", got, want)
	}
	if !strings.Contains(got, "F is new, with complexity 20 (limit 15)%0A%0AWhy: ") {
		t.Errorf("the message is missing: %q", got)
	}
}
