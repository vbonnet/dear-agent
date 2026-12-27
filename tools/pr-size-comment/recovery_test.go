package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// installCapturingGh installs a fake gh that lists one marker comment whose
// body is priorBody, and copies whatever body a PATCH sends into the
// returned file, so a test can read exactly what the command would publish.
func installCapturingGh(t *testing.T, priorBody string) string {
	t.Helper()
	dir := t.TempDir()
	prior := filepath.Join(dir, "prior.md")
	if err := os.WriteFile(prior, []byte(priorBody), 0o600); err != nil {
		t.Fatalf("write prior body: %v", err)
	}
	captured := filepath.Join(dir, "patched.md")
	installFakeGhScript(t, fmt.Sprintf(`#!/bin/sh
for a in "$@"; do
  case "$a" in
    --paginate) echo 999; exit 0 ;;
    body=@*) cp "${a#body=@}" %q; exit 0 ;;
  esac
done
cat %q
exit 0
`, captured, prior))
	return captured
}

func readCaptured(t *testing.T, path string) string {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no PATCH body was captured: %v", err)
	}
	return string(got)
}

// A fresh, clean CRAP verdict must not be replaced by the previous finding
// just because a different detector (scope) is the one that failed.
// PRSIZECOMMENT-03 gates CRAP recovery on the CRAP step alone.
func TestUpsertCommentDoesNotRecoverCrapWhenOnlyScopeFailed(t *testing.T) {
	prior := composeBody(inputs{reasons: "old oversized finding", changedLines: "9", changedFiles: "1", topLevelAreas: "1",
		crapReport: "old code-health finding\n"}, "")
	captured := installCapturingGh(t, prior)

	in := inputs{crapOutcome: "success", scopeOutcome: "failure", concernOutcome: "success"}
	var stderr bytes.Buffer
	if got := upsertComment(t.Context(), "o/r", "1", in, true, &stderr); got != 0 {
		t.Fatalf("upsertComment() = %d, want 0; stderr=%q", got, stderr.String())
	}
	body := readCaptured(t, captured)
	if strings.Contains(body, "old code-health finding") {
		t.Errorf("republished a stale code-health finding over a fresh clean verdict:\n%s", body)
	}
	if !strings.Contains(body, "old oversized finding") {
		t.Errorf("the failed scope detector's last result must still be recovered:\n%s", body)
	}
}

// A repository path may contain the literal crap-section marker. Rendered
// verbatim inside the concern section, it sits before the real delimiter, so
// the next run's recovery would begin in the middle of that path.
func TestComposeBodyNeutralizesMarkersInRepositoryContent(t *testing.T) {
	body := composeBody(inputs{
		concernReason: "- moved `pkg/<!-- crap-section -->/x.go` and `pkg/<!-- concern-section -->/y.go`",
		crapReport:    "real code-health finding\n",
	}, "")

	if got := extractCrapSection(body); got != "real code-health finding\n" {
		t.Errorf("extractCrapSection() = %q, want only the real code-health finding", got)
	}
	if got := extractConcernSection(body); !strings.Contains(got, "x.go") || !strings.Contains(got, "y.go") {
		t.Errorf("extractConcernSection() = %q, want the whole concern reason", got)
	}
	if strings.Count(body, crapSectionMarker) != 1 || strings.Count(body, concernSectionMarker) != 1 {
		t.Errorf("repository content forged a section marker:\n%s", body)
	}
}

// The workflow passes every input through env: and calls the command with no
// arguments, which is what keeps its run: block under the 20-line shell cap.
func TestRunReadsInputsFromEnvironment(t *testing.T) {
	installFakeGh(t, 1)
	t.Setenv("REPO", "o/r")
	t.Setenv("PR_NUMBER", "7")
	t.Setenv("SHOULD_COMMENT", "true")
	t.Setenv("CRAP_OUTCOME", "success")
	var stdout, stderr bytes.Buffer
	// The fake gh fails every call, so reaching the upsert path at all shows
	// -repo, -pr, and -should-comment were all read from the environment;
	// a usage error would return 2 before any gh call.
	if got := run(t.Context(), nil, &stdout, &stderr); got != exitFailedOperation {
		t.Errorf("run() with inputs only in the environment = %d, want %d; stderr=%q", got, exitFailedOperation, stderr.String())
	}
}
