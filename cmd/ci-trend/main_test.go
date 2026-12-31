package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const asOf = "2026-08-20T12:00:00Z"

// broken is a schedule that failed three times in a row.
const broken = `{"repo": "o/r", "default_branch": "main", "now": "2026-08-20T12:00:00Z", "runs": [
	{"id": 3, "workflow": ".github/workflows/nightly.yml", "event": "schedule", "branch": "main", "created": "2026-08-20T03:00:00Z", "conclusion": "failure"},
	{"id": 2, "workflow": ".github/workflows/nightly.yml", "event": "schedule", "branch": "main", "created": "2026-08-19T03:00:00Z", "conclusion": "failure"},
	{"id": 1, "workflow": ".github/workflows/nightly.yml", "event": "schedule", "branch": "main", "created": "2026-08-18T03:00:00Z", "conclusion": "failure"}
]}`

func call(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return code, stdout.String()
}

func writeFile(t *testing.T, body string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "file.json")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{}, {"--data", "x", "--as-of", "yesterday"}, {"--data", "x", "extra"}, {"--nope"},
	} {
		if code, _ := call(t, args...); code != exitUsage {
			t.Errorf("%v: exit %d, want %d", args, code, exitUsage)
		}
	}
}

func TestReportsAFinding(t *testing.T) {
	file := writeFile(t, broken)
	code, out := call(t, "--data", file)
	if code != exitDegraded || !strings.Contains(out, "[broken] nightly.yml: its last 3 finished runs all failed (run 3)") {
		t.Errorf("exit %d\n%s", code, out)
	}
	code, out = call(t, "--data", file, "--json")
	var got report
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got.CheckedAt.Format(time.RFC3339) != asOf { // the moment saved with the runs
		t.Errorf("checked_at = %s, want %s", got.CheckedAt, asOf)
	}
	if code != exitDegraded || got.Status != "degraded" || len(got.Repos) != 1 || len(got.Repos[0].Findings) != 1 {
		t.Errorf("exit %d, report = %+v", code, got)
	}
}

func TestAsOfReadsNoLaterRun(t *testing.T) {
	file := writeFile(t, broken)
	if code, out := call(t, "--data", file, "--as-of", "2026-08-20T02:59:59Z"); code != exitHealthy {
		t.Errorf("exit %d\n%s", code, out)
	}
	if code, out := call(t, "--data", file, "--as-of", "2026-08-20T03:00:00Z"); code != exitDegraded || !strings.Contains(out, "[broken] nightly.yml") {
		t.Errorf("at the third failure: exit %d\n%s", code, out)
	}
}

func TestSavedRuns(t *testing.T) {
	file := writeFile(t, `{"repo":"o/r","runs":[],"disabled":["quiet.yml"]}`)
	if code, out := call(t, "--data", file); code != exitDegraded || !strings.Contains(out, "[off] quiet.yml") {
		t.Errorf("exit %d\n%s", code, out)
	}
	if code, out := call(t, "--data", file, "--as-of", asOf); code != exitHealthy {
		t.Errorf("nobody knows whether it was off then: exit %d\n%s", code, out)
	}
	for _, unreadable := range []string{file + "x", writeFile(t, "{")} {
		if code, out := call(t, "--data", unreadable); code != exitDown || !strings.Contains(out, "DOWN") {
			t.Errorf("unreadable file: exit %d\n%s", code, out)
		}
	}
}
