package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/vbonnet/dear-agent/pkg/cihealth"
)

const (
	testRepo   = "o/r"
	testRunURL = "https://github.com/o/r/actions/runs/42"

	// Comment bodies as JSON strings hold them, hence the escaped newline.
	diagnosisBody    = diagnosisMarker + `\n## Diagnosis`
	inconclusiveBody = "Could not read the logs, so there is no diagnosis yet."
	reopenedBody     = reopenedMarker + `\nRed again`
)

func stamp(ago time.Duration) string {
	return time.Now().Add(-ago).UTC().Format(time.RFC3339)
}

func commentJSON(login, body string, ago time.Duration) string {
	return `{"login":"` + login + `","created_at":"` + stamp(ago) + `","body":"` + body + `"}` + "\n"
}

// fakeGH puts a gh on PATH that answers comment reads with comments, answers
// issue lists with list, answers a read of the issue itself with issueBody
// (empty when not given), and logs every call. A comments value of "FAIL"
// makes the read fail.
func fakeGH(t *testing.T, comments, list string, issueBody ...string) (calls func() string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls.log")
	write := func(name, content string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("comments", comments, 0o600)
	write("list", list, 0o600)
	write("issue", strings.Join(issueBody, ""), 0o600)
	write("gh", `#!/bin/sh
dir=$(dirname "$0")
echo "$*" | tr '\n' ' ' >> "$dir/calls.log"; echo >> "$dir/calls.log"
case "$1 $2" in
  "api --paginate") grep -q '^FAIL' "$dir/comments" && exit 1
    case "$3" in *since=*) cat "$dir/comments" ;; *) if [ -f "$dir/history" ]; then cat "$dir/history"; else cat "$dir/comments"; fi ;; esac ;;
  "issue list") cat "$dir/list" ;;
  "api repos/"*) cat "$dir/issue" ;;
esac
`, 0o700)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		out, err := os.ReadFile(log)
		if err != nil {
			return ""
		}
		return string(out)
	}
}

func TestUpdateOpenIncident(t *testing.T) {
	run := mainRun{HeadSHA: "0123456789", URL: testRunURL}
	reported := commentJSON(sweepLogin, "Still red at [`0123456`]("+testRunURL+").", time.Hour)
	diagnosis := commentJSON(triageLogin, diagnosisBody, 24*time.Hour)
	retro := cihealth.Retro{FailingCheck: "Build", Finding: cihealth.Finding{Class: cihealth.ClassSelectionGap}}

	tests := []struct {
		name        string
		comments    string
		wantQueued  bool
		wantComment bool
	}{
		{"new run on a diagnosed incident only comments", diagnosis, false, true},
		{"known run on a diagnosed incident does not comment", diagnosis + reported, false, false},
		{"known run nobody diagnosed is queued again without a comment", reported, true, false},
		{"new run nobody diagnosed is queued and commented", "", true, true},
		{"a comment that establishes nothing is not a diagnosis", commentJSON(triageLogin, inconclusiveBody, time.Hour) + reported, true, false},
		{"a diagnosis from before the incident was reopened has expired", diagnosis + commentJSON(sweepLogin, reopenedBody, 2*time.Hour) + reported, true, false},
		{"a stranger posting the run link does not silence the sweep", diagnosis + commentJSON("someone", "("+testRunURL+")", time.Hour), false, true},
		{"unreadable comments still comment and leave the queue alone", "FAIL", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := fakeGH(t, tt.comments, "")
			if err := updateOpenIncident(testRepo, 7, retro, run, io.Discard); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(calls(), "--add-label "+queuedLabel); got != tt.wantQueued {
				t.Errorf("queued = %v, want %v\n%s", got, tt.wantQueued, calls())
			}
			wantCleared := !tt.wantQueued && tt.comments != "FAIL"
			if got := strings.Contains(calls(), "--remove-label "+queuedLabel); got != wantCleared {
				t.Errorf("taken off the queue = %v, want %v\n%s", got, wantCleared, calls())
			}
			if got := strings.Contains(calls(), "issue comment 7"); got != tt.wantComment {
				t.Errorf("commented = %v, want %v\n%s", got, tt.wantComment, calls())
			}
			// The triage agent works from this run's classification and ROI.
			if got := strings.Contains(calls(), "**Classification: `selection-gap`**"); got != tt.wantComment {
				t.Errorf("carried this run's brief = %v, want %v\n%s", got, tt.wantComment, calls())
			}
		})
	}
}

func TestDiagnosisExpires(t *testing.T) {
	now := time.Now()
	comments := []issueComment{{Login: triageLogin, Body: diagnosisMarker, CreatedAt: now.Add(-diagnosisShelfLife - time.Hour)}}
	if !diagnosedSince(comments, now.Add(-diagnosisShelfLife-2*time.Hour)) {
		t.Fatal("the diagnosis is not recognized at all")
	}
	if diagnosedSince(comments, now.Add(-diagnosisShelfLife)) {
		t.Fatal("a diagnosis older than its shelf life still counts")
	}
}

func TestAcknowledge(t *testing.T) {
	dispatched := time.Now().Add(-10 * time.Minute)
	tests := []struct {
		name        string
		comments    string
		wantCleared bool
		wantMarker  bool
		wantErr     bool
	}{
		{"a diagnosis clears the queue label", commentJSON(triageLogin, diagnosisBody, 5*time.Minute), true, false, false},
		{"an older diagnosis does not count for this dispatch", commentJSON(triageLogin, diagnosisBody, time.Hour), false, true, false},
		{"another commenter is not a diagnosis", commentJSON("someone", diagnosisBody, 5*time.Minute), false, true, false},
		{"a comment that could not diagnose keeps it queued", commentJSON(triageLogin, inconclusiveBody, 5*time.Minute), false, true, false},
		{"quoting the marker further down is not a diagnosis", commentJSON(triageLogin, inconclusiveBody+diagnosisMarker, 5*time.Minute), false, true, false},
		{"silence keeps it queued and records the attempt", "", false, true, false},
		{"unreadable comments keep it queued and fail the step", "FAIL", false, false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := fakeGH(t, tt.comments, "")
			err := acknowledge(testRepo, 7, dispatched, io.Discard, io.Discard)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want error %v", err, tt.wantErr)
			}
			if got := strings.Contains(calls(), "--remove-label "+queuedLabel); got != tt.wantCleared {
				t.Errorf("cleared = %v, want %v\n%s", got, tt.wantCleared, calls())
			}
			if got := strings.Contains(calls(), noDiagnosisMarker); got != tt.wantMarker {
				t.Errorf("recorded = %v, want %v\n%s", got, tt.wantMarker, calls())
			}
		})
	}
}

func TestNextIncidentPassesOverExhaustedOnes(t *testing.T) {
	queued := []queuedIncident{{Number: 1}, {Number: 2}, {Number: 3}}
	counts := map[int]int{1: maxUndiagnosedDispatches, 2: maxUndiagnosedDispatches - 1}
	got, found := nextIncident(queued, func(n int) (int, bool) { return counts[n], true }, io.Discard)
	if !found || got.Number != 2 {
		t.Fatalf("got #%d (found %v), want #2", got.Number, found)
	}

	// Not knowing is not the same as exhausted.
	got, found = nextIncident(queued[:1], func(int) (int, bool) { return 0, false }, io.Discard)
	if !found || got.Number != 1 {
		t.Fatalf("got #%d (found %v), want #1 when its attempts are unreadable", got.Number, found)
	}
}

func TestAnnounceQueuedIncident(t *testing.T) {
	attempt := commentJSON(sweepLogin, noDiagnosisMarker, time.Hour)
	forged := commentJSON("someone", noDiagnosisMarker, time.Hour)
	aged := commentJSON(sweepLogin, noDiagnosisMarker, undiagnosedWindow+time.Hour)
	list := `[{"number":9,"title":"main red — A / b"}]`

	tests := []struct {
		name     string
		comments string
		list     string
		want     string
	}{
		{"oldest queued incident", "", list, "NEW INCIDENT: main red — A / b\nNEW INCIDENT NUMBER: 9\n"},
		{"nothing queued", "", "[]", ""},
		{"used up its attempts", strings.Repeat(attempt, maxUndiagnosedDispatches), list,
			"Passing over #9: 3 dispatches without a diagnosis in the last week\n"},
		{"markers from anyone else do not count", strings.Repeat(forged, maxUndiagnosedDispatches), list,
			"NEW INCIDENT: main red — A / b\nNEW INCIDENT NUMBER: 9\n"},
		{"attempts from before it was reopened do not count", strings.Repeat(attempt, maxUndiagnosedDispatches) + commentJSON(sweepLogin, reopenedBody, time.Minute) + attempt, list,
			"NEW INCIDENT: main red — A / b\nNEW INCIDENT NUMBER: 9\n"},
		{"attempts since it was reopened do", commentJSON(sweepLogin, reopenedBody, 2*time.Hour) + strings.Repeat(attempt, maxUndiagnosedDispatches), list,
			"Passing over #9: 3 dispatches without a diagnosis in the last week\n"},
		{"attempts age out", strings.Repeat(aged, maxUndiagnosedDispatches), list,
			"NEW INCIDENT: main red — A / b\nNEW INCIDENT NUMBER: 9\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakeGH(t, tt.comments, tt.list)
			var out bytes.Buffer
			if err := announceQueuedIncident(testRepo, &out, io.Discard); err != nil {
				t.Fatal(err)
			}
			if out.String() != tt.want {
				t.Errorf("announced %q, want %q", out.String(), tt.want)
			}
		})
	}
}

func TestReopeningStartsANewEpisode(t *testing.T) {
	calls := fakeGH(t, "", "7 CLOSED\n")
	if err := upsertRetro(testRepo, cihealth.Retro{FailingCheck: "Build"}, mainRun{HeadSHA: "0123456789", URL: testRunURL}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(calls(), "--body "+reopenedMarker) {
		t.Fatalf("the reopening comment does not open with its marker\n%s", calls())
	}
	// Reopening comes last, because an open incident is never marked again.
	if comment, reopen := strings.Index(calls(), "issue comment 7"), strings.Index(calls(), "issue reopen 7"); comment < 0 || reopen < comment {
		t.Fatalf("want the comment before the reopening\n%s", calls())
	}
}

// The agent only knows the marker from its prompt, so the two must agree. And
// it has to be stopped before the job is, or nothing records the attempt.
func TestTriageWorkflowContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "main-health-watchdog.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^ +` + regexp.QuoteMeta(diagnosisMarker) + `$`).Match(raw) {
		t.Errorf("the triage prompt does not show %q on a line of its own", diagnosisMarker)
	}
	var workflow struct {
		Jobs map[string]struct {
			Timeout int `yaml:"timeout-minutes"`
			Steps   []struct {
				ID      string `yaml:"id"`
				Timeout int    `yaml:"timeout-minutes"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	job, agentLimit := workflow.Jobs["triage"], 0
	for _, step := range job.Steps {
		if step.ID == "triage" {
			agentLimit = step.Timeout
		}
	}
	if agentLimit <= 0 || agentLimit > job.Timeout-5 {
		t.Errorf("the agent may run %d of the job's %d minutes, want at least 5 left", agentLimit, job.Timeout)
	}
}

func TestAcknowledgeNeedsADispatchTime(t *testing.T) {
	var stderr bytes.Buffer
	if code := run([]string{"-repo", testRepo, "-acknowledge", "7"}, io.Discard, &stderr); code != 2 {
		t.Fatalf("exit = %d, want 2; stderr %q", code, stderr.String())
	}
}

// TestUpdateOpenIncident_DoesNotReattribute: a check that stays red across
// merges was attributed when the incident opened. A "Still red" update for a
// later merge must not carry a ci-escape marker, or `agm trust escapes` would
// blame every pull request that merely inherited the failure.
func TestUpdateOpenIncident_DoesNotReattribute(t *testing.T) {
	calls := fakeGH(t, "", "")
	run := mainRun{HeadSHA: "0123456789", URL: testRunURL}
	retro := cihealth.Retro{FailingCheck: "Build", MainSHA: "0123456789", PRNumber: 42, Finding: cihealth.Finding{Class: cihealth.ClassSelectionGap}}
	if retro.EscapeMarker() == "" {
		t.Fatal("precondition: this retro would carry a marker in a new brief")
	}
	if err := updateOpenIncident(testRepo, 7, retro, run, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(calls(), "issue comment 7") {
		t.Fatalf("expected a Still red comment:\n%s", calls())
	}
	if strings.Contains(calls(), "ci-escape:") {
		t.Errorf("Still red comment carries an attribution marker:\n%s", calls())
	}
}

// TestRunCarriesThePRNumberIntoTheMarker checks the standalone analysis path
// end to end: a pull request given with -pr reaches the brief's marker.
func TestRunCarriesThePRNumberIntoTheMarker(t *testing.T) {
	fakeGH(t, "", "")
	var stdout, stderr bytes.Buffer
	code := run([]string{"-repo", testRepo, "-check", "Build", "-sha", "abc123", "-pr", "42",
		"-escapes", "1", "-prevention-minutes", "5"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("run exited %d\nstderr: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "<!-- ci-escape: pr=42 sha=abc123 class=") {
		t.Errorf("brief has no marker for PR 42:\n%s", stdout.String())
	}
}

// TestRunLookedUpPRIsNotCreditedWithTheOnset: without -pr, standalone mode
// finds the pull request that merged the SHA, which proves nothing about
// where the failure started, so the brief names it without a marker.
func TestRunLookedUpPRIsNotCreditedWithTheOnset(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
case "$1 $2" in
  "api repos/` + testRepo + `/commits/abc123/pulls") echo 42 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var stdout, stderr bytes.Buffer
	code := run([]string{"-repo", testRepo, "-check", "Build", "-sha", "abc123",
		"-escapes", "1", "-prevention-minutes", "5"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("run exited %d\nstderr: %s", code, stderr.String())
	}
	body := stdout.String()
	if strings.Contains(body, "ci-escape:") || strings.Contains(body, "Introduced by") {
		t.Errorf("a looked-up pull request was credited with the failure:\n%s", body)
	}
	if !strings.Contains(body, "Head of `main` was #42") {
		t.Errorf("brief does not name the looked-up pull request as the head of main:\n%s", body)
	}
}

// TestUpdateOpenIncident_AttributesOnceTheOnsetIsProven: when the brief that
// opened the episode named this run but carried no marker (its onset could
// not be proven then), a later sweep that proves it posts the marker once,
// even though the run was already reported. Anything else stays unattributed.
func TestUpdateOpenIncident_AttributesOnceTheOnsetIsProven(t *testing.T) {
	run := mainRun{HeadSHA: "0123456789", URL: testRunURL}
	retro := cihealth.Retro{FailingCheck: "Build", MainSHA: "0123456789", PRNumber: 42, Finding: cihealth.Finding{Class: cihealth.ClassSelectionGap}}
	marker := retro.EscapeMarker()
	reported := commentJSON(sweepLogin, "Still red at [`0123456`]("+testRunURL+").", time.Hour)
	openerForRun := "`Build` is failing on `main` at [`0123456`](" + testRunURL + ")."
	otherRun := "`Build` is failing on `main` at [`fedcba9`](https://github.com/o/r/actions/runs/41)."

	tests := []struct {
		name, comments, issue string
		wantMarker            bool
	}{
		{"opener named this run without a marker", reported, openerForRun, true},
		{"opener already carried the marker", reported, openerForRun + "\n" + marker, false},
		{"an earlier update already attributed it", reported + commentJSON(sweepLogin, marker, 30*time.Minute), openerForRun, false},
		{"opener was about another run", reported, otherRun, false},
		{"a reopening comment for this run opens the episode", commentJSON(sweepLogin, reopenedMarker+" ("+testRunURL+")", 2*time.Hour), otherRun, true},
		{"unreadable comments never attribute", "FAIL", openerForRun, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := fakeGH(t, tt.comments, "", tt.issue)
			if err := updateOpenIncident(testRepo, 7, retro, run, io.Discard); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(calls(), "ci-escape: pr=42"); got != tt.wantMarker {
				t.Errorf("posted the marker = %v, want %v\n%s", got, tt.wantMarker, calls())
			}
		})
	}
}

// withHistory makes the fake gh answer a read of every comment (no since) with
// history, while reads within the diagnosis window keep their own answer.
func withHistory(t *testing.T, history string) {
	t.Helper()
	ghPath, err := exec.LookPath("gh")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(ghPath), "history"), []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestUpdateOpenIncident_AttributionReadsTheWholeEpisode: an incident can stay
// red past the diagnosis window, so a marker or a reopening comment older than
// the window still decides whether attribution is pending.
func TestUpdateOpenIncident_AttributionReadsTheWholeEpisode(t *testing.T) {
	run := mainRun{HeadSHA: "0123456789", URL: testRunURL}
	retro := cihealth.Retro{FailingCheck: "Build", MainSHA: "0123456789", PRNumber: 42, Finding: cihealth.Finding{Class: cihealth.ClassSelectionGap}}
	old := diagnosisShelfLife + 10*24*time.Hour
	reported := commentJSON(sweepLogin, "Still red at [`0123456`]("+testRunURL+").", time.Hour)
	openerForRun := "`Build` is failing on `main` at [`0123456`](" + testRunURL + ")."
	otherRun := "`Build` is failing on `main` at [`fedcba9`](https://github.com/o/r/actions/runs/41)."

	tests := []struct {
		name, history, issue string
		wantMarker           bool
	}{
		{"a marker older than the window still counts", commentJSON(sweepLogin, retro.EscapeMarker(), old) + reported, openerForRun, false},
		{"a reopening older than the window still opens the episode", commentJSON(sweepLogin, reopenedMarker+" ("+testRunURL+")", old) + reported, otherRun, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := fakeGH(t, reported, "", tt.issue)
			withHistory(t, tt.history)
			if err := updateOpenIncident(testRepo, 7, retro, run, io.Discard); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(calls(), "ci-escape: pr=42"); got != tt.wantMarker {
				t.Errorf("posted the marker = %v, want %v\n%s", got, tt.wantMarker, calls())
			}
		})
	}
}
