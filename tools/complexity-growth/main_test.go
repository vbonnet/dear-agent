package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

	check := func(wantCode int, wantOut string, args ...string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), append([]string{"-repo", dir}, args...), &stdout, &stderr)
		if out := stdout.String() + stderr.String(); code != wantCode || !strings.Contains(out, wantOut) {
			t.Errorf("run(%q) = %d, want %d with %q; output:\n%s", args, code, wantCode, wantOut, out)
		}
	}

	check(exitOK, "No function grew", "-base", "main")
	writeFunc(t, dir, 16)
	check(exitGrown, "p.go:3: F went from complexity 15 to 16 (limit 15)", "-base", "main")
	check(exitGrown, "//nolint:gocyclo // <reason>", "-base", "main")
	check(exitOK, "No function grew", "-base", "main", "-head", "HEAD")
	check(exitError, "origin/main")
	check(exitError, "flag provided but not defined", "-nope")
}
