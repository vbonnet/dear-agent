package validator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/pkg/reviewpersona"
)

func TestGateLedgerStamp(t *testing.T) {
	tests := []struct {
		name   string
		record func(*GateLedger)
		want   string
	}{
		{"nothing ran", func(*GateLedger) {}, "none"},
		{
			"only skips",
			func(l *GateLedger) { l.skip(GateReview, "no review model credentials") },
			"none; review=skipped (no review model credentials)",
		},
		{
			"mixed",
			func(l *GateLedger) {
				l.pass(GateBuild, "")
				l.skip(GateTests, "no test command for java")
				l.pass(GateCodeVerification, "cached")
			},
			"build=passed; tests=skipped (no test command for java); code-verification=passed (cached)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := &GateLedger{}
			tt.record(l)
			if got := l.Stamp(); got != tt.want {
				t.Errorf("Stamp() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGateLedgerNilIsSafe(t *testing.T) {
	var l *GateLedger
	l.pass(GateBuild, "")
	l.skip(GateTests, "x")
	if got := l.Stamp(); got != "none" {
		t.Errorf("nil ledger Stamp() = %q, want none", got)
	}
}

// TestCompilationSkipIsRecordedNotPassed pins that a BUILD with no
// recognizable language records build and tests as skipped instead of letting
// the non-blocking skip read as a pass.
func TestCompilationSkipIsRecordedNotPassed(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("docs only"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := &GateLedger{}
	if err := validateCompilation(dir, "BUILD", l); err != nil {
		t.Fatalf("validateCompilation: %v", err)
	}
	want := "none; build=skipped (no recognized project language); tests=skipped (no recognized project language)"
	if got := l.Stamp(); got != want {
		t.Errorf("Stamp() = %q, want %q", got, want)
	}
}

// TestUnknownLanguageTestsAreSkippedNotCounted pins that runTests no longer
// reports a fake test count when it has no command to run.
func TestUnknownLanguageTestsAreSkippedNotCounted(t *testing.T) {
	res, err := runTests(t.TempDir(), "cobol")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Skipped || res.TestCount != 0 {
		t.Errorf("runTests(unknown) = skipped %v, count %d; want skipped with no tests counted", res.Skipped, res.TestCount)
	}
}

func TestReviewGateSkipWithoutCredentialsIsRecorded(t *testing.T) {
	// No backend resolved, the way Resolve answers when no login, key or
	// Vertex project is set up.
	withReview(t, nil, nil, nil)
	l := &GateLedger{}
	if err := ValidateGate(t.TempDir(), "PLAN", nil, l); err != nil {
		t.Fatalf("ValidateGate: %v", err)
	}
	if got, want := l.Stamp(), "none; review=skipped (no review model credentials)"; got != want {
		t.Errorf("Stamp() = %q, want %q", got, want)
	}

	l = &GateLedger{}
	if err := ValidateGate(t.TempDir(), "CHARTER", nil, l); err != nil {
		t.Fatalf("ValidateGate: %v", err)
	}
	if got := l.Entries(); len(got) != 0 {
		t.Errorf("phase with no review gate recorded %v", got)
	}
}

// TestAdvisoryReviewThatDidNotRunIsNotAPass pins that an advisory review
// gate which lets completion through without a successful review (here every
// persona review breaks, so no persona votes) is recorded as not passed.
func TestAdvisoryReviewThatDidNotRunIsNotAPass(t *testing.T) {
	withReview(t, []reviewpersona.Backend{reviewpersona.BackendAPI}, nil,
		func(context.Context, string, string, string, string) (*Vote, error) {
			return nil, errors.New("review crashed")
		})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SPEC-solution-requirements.md"), []byte("# SPEC\n\nWhen X, the system shall Y.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := &GateLedger{}
	if err := ValidateGate(dir, "SPEC", nil, l); err != nil {
		t.Fatalf("advisory gate blocked: %v", err)
	}
	entries := l.Entries()
	if len(entries) != 1 || entries[0].Gate != GateReview || entries[0].Result != ResultNotPassed {
		t.Fatalf("want review=not-passed, got %v", entries)
	}
	if got := l.Stamp(); !strings.HasPrefix(got, "none; review=not-passed (") {
		t.Errorf("Stamp() = %q, want a none stamp naming the review result", got)
	}
}
