package main

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRebaseFailureDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		name      string
		message   string
		want      string
		truncated bool
	}{
		{"cause", "head changed\n  please retry\n", "head changed please retry", false},
		{"blank", "   \n", "", false},
		{"bounded UTF-8", "a" + strings.Repeat("→", 2000), "a→", true},
		{"invalid UTF-8", "retry\xff", "retry", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := runStreaming(context.Background(), 5*time.Second, "sh", "-c",
				`printf '%s' "$1" >&2; exit 17`, "test", tc.message)
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 17 {
				t.Fatalf("lost child exit status: %v", err)
			}
			diagnostic := err.Error()
			if !utf8.ValidString(diagnostic) || strings.ContainsAny(diagnostic, "\r\n") {
				t.Fatalf("audit diagnostic must be a single UTF-8 line: %q", diagnostic)
			}
			if !strings.Contains(diagnostic, tc.want) || !strings.Contains(diagnostic, "exit status 17") {
				t.Fatalf("missing cause or exit status: %q", diagnostic)
			}
			if len(diagnostic) > 2048 || strings.HasSuffix(diagnostic, "...") != tc.truncated {
				t.Fatalf("incorrect diagnostic truncation (%d bytes)", len(diagnostic))
			}
		})
	}
}

// TestStderrCaptureIsBounded: runStreaming keeps a copy of the child's stderr
// for the error. That copy must stay bounded however much the child writes, or
// a runaway child grows the daemon's memory without limit. It must also report
// every byte as written: io.MultiWriter aborts on a short write, which would
// cut off the stderr stream to the log as well.
func TestStderrCaptureIsBounded(t *testing.T) {
	var c stderrCapture
	chunk := []byte(strings.Repeat("y", 64*1024))
	for range 64 { // 4 MiB in total
		n, err := c.Write(chunk)
		if err != nil || n != len(chunk) {
			t.Fatalf("Write = (%d, %v), want (%d, nil)", n, err, len(chunk))
		}
	}
	if got := len(c.String()); got > maxStderrCapture {
		t.Fatalf("captured %d bytes, want at most %d", got, maxStderrCapture)
	}
	// The cap must still leave commandError enough to detect truncation.
	if len(c.String()) <= maxStderrInError {
		t.Fatalf("captured %d bytes, want more than %d so truncation is detectable", len(c.String()), maxStderrInError)
	}
}
