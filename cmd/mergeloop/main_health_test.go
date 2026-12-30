package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// fakeRun is one run on main. jobs is "name=conclusion" pairs.
type fakeRun struct {
	workflow   int64
	number     int64
	attempt    int
	conclusion string // empty while the run is unfinished
	jobs       string
	event      string // "push" when empty
}

// fakeMain answers as GitHub would for these runs.
func fakeMain(runs ...fakeRun) func(context.Context, []string) ([]byte, error) {
	return func(_ context.Context, args []string) ([]byte, error) {
		call := strings.Join(args, " ")
		switch call {
		case "api repos/o/r":
			return []byte(`{"default_branch":"trunk"}`), nil
		}
		var wanted, workflow = "push", int64(0)
		if call != "api -X GET repos/o/r/actions/runs -f branch=trunk -f event=push -f per_page=100" {
			_, _ = fmt.Sscanf(call, "api -X GET repos/o/r/actions/workflows/%d/runs -f branch=trunk -f event=%s -f per_page=20", &workflow, &wanted)
		}
		if workflow != 0 || strings.Contains(call, "/actions/runs -f") {
			list := []map[string]any{}
			for i, r := range runs {
				event := cmp.Or(r.event, "push")
				if event != wanted || (workflow != 0 && r.workflow != workflow) {
					continue
				}
				status := "completed"
				if r.conclusion == "" {
					status = "in_progress"
				}
				list = append(list, map[string]any{"id": i + 1, "name": fmt.Sprintf("W%d", r.workflow), "workflow_id": r.workflow, "event": event,
					"run_number": r.number, "run_attempt": max(r.attempt, 1), "head_sha": fmt.Sprintf("c%d-0000000000", r.number),
					"status": status, "conclusion": r.conclusion})
			}
			return json.Marshal(map[string]any{"workflow_runs": list})
		}
		for i, r := range runs {
			if call != fmt.Sprintf("api --paginate --slurp repos/o/r/actions/runs/%d/jobs?filter=latest&per_page=100", i+1) {
				continue
			}
			jobs := []map[string]string{}
			for pair := range strings.FieldsSeq(r.jobs) {
				name, conclusion, _ := strings.Cut(pair, "=")
				jobs = append(jobs, map[string]string{"name": name, "conclusion": conclusion})
			}
			return json.Marshal([]map[string]any{{"jobs": jobs}})
		}
		return nil, errors.New("HTTP 404: " + call)
	}
}

// MLC-28: a job that failed on main stops the loop until the same job passes.
func TestBrokenMainPause(t *testing.T) {
	const green = "test=success gate=success"
	broken := fakeRun{workflow: 1, number: 1, conclusion: "failure", jobs: "test=failure gate=failure"}
	for name, tc := range map[string]struct {
		runs []fakeRun
		want string // in the reason, or empty when the loop may go on
	}{
		"all pass":                         {[]fakeRun{{1, 2, 0, "success", green, ""}, {1, 1, 0, "success", green, ""}}, ""},
		"the newest failed":                {[]fakeRun{{1, 2, 0, "failure", "test=failure gate=failure", ""}, {1, 1, 0, "success", green, ""}}, "trunk is broken: W1 failed on c2-0000 (gate, test)"},
		"another workflow failed":          {[]fakeRun{{1, 1, 0, "success", green, ""}, {2, 1, 0, "timed_out", "scan=timed_out", ""}}, "W2 failed on c1-0000 (scan)"},
		"fixed since":                      {[]fakeRun{{1, 2, 0, "success", green, ""}, broken}, ""},
		"fixed, listed out of order":       {[]fakeRun{broken, {1, 2, 0, "success", green, ""}}, ""},
		"next one unfinished":              {[]fakeRun{{1, 2, 0, "", "", ""}, broken}, "W1 failed on c1-0000"},
		"next one cancelled":               {[]fakeRun{{1, 2, 0, "cancelled", "test=cancelled gate=failure", ""}, broken}, "W1 failed on c1-0000"},
		"next one skipped the tests":       {[]fakeRun{{1, 2, 0, "success", "test=skipped gate=success", ""}, broken}, "W1 failed on c1-0000 (test)"},
		"fixed before one that skips":      {[]fakeRun{{1, 3, 0, "success", "test=skipped gate=success", ""}, {1, 2, 0, "success", green, ""}, broken}, ""},
		"passed in a cancelled run":        {[]fakeRun{{1, 3, 0, "success", "test=skipped gate=success", ""}, {1, 2, 0, "cancelled", "test=success", ""}, broken}, ""},
		"other job failed later":           {[]fakeRun{{1, 2, 0, "failure", "lint=failure test=success gate=success", ""}, broken}, "W1 failed on c2-0000 (lint)"},
		"cancelled, so its gate failed":    {[]fakeRun{{1, 2, 0, "cancelled", "test=cancelled gate=failure", ""}, {1, 1, 0, "success", green, ""}}, ""},
		"only the newest unfinished":       {[]fakeRun{{1, 2, 0, "", "", ""}, {1, 1, 0, "success", green, ""}}, ""},
		"running again":                    {[]fakeRun{{1, 2, 2, "", "", ""}, {1, 1, 0, "success", green, ""}}, "W1 is running again on c2-0000"},
		"never got to a job":               {[]fakeRun{{1, 2, 0, "startup_failure", "", ""}, {1, 1, 0, "success", green, ""}}, "W1 failed on c2-0000 (before any job)"},
		"workflow file repaired":           {[]fakeRun{{1, 3, 0, "success", green, ""}, {1, 2, 0, "startup_failure", "", ""}}, ""},
		"a daily run passed since":         {[]fakeRun{{1, 3, 0, "success", "gate=success", ""}, {1, 2, 0, "success", green, "schedule"}, broken}, ""},
		"a person's run passed since":      {[]fakeRun{{1, 2, 0, "success", green, "workflow_dispatch"}, broken}, ""},
		"a daily run passed before":        {[]fakeRun{{1, 3, 0, "failure", "test=failure", ""}, {1, 2, 0, "success", green, "schedule"}}, "W1 failed on c3-0000"},
		"broken again after a daily run":   {[]fakeRun{{1, 3, 0, "failure", "test=failure", ""}, {1, 2, 0, "success", green, "schedule"}, broken}, "W1 failed on c3-0000"},
		"a daily run failed since the fix": {[]fakeRun{{1, 3, 0, "failure", "test=failure", "schedule"}, {1, 2, 0, "success", green, ""}, broken}, ""},
		"only a daily run failed":          {[]fakeRun{{1, 2, 0, "failure", "test=failure", "schedule"}, {1, 1, 0, "success", green, ""}}, ""},
		"two jobs share a name":            {[]fakeRun{{1, 1, 0, "failure", "test=failure test=success", ""}}, "(test)"},
	} {
		t.Run(name, func(t *testing.T) {
			paused, reason, err := (&brokenMainPause{repo: "o/r", fetch: fakeMain(tc.runs...)}).Paused(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if paused != (tc.want != "") || !strings.Contains(reason, tc.want) {
				t.Errorf("paused=%v reason=%q, want %q", paused, reason, tc.want)
			}
		})
	}
}

// An answer that is missing or incomplete is an error, which stops the loop too.
func TestBrokenMainPauseNeedsAWholeAnswer(t *testing.T) {
	good := fakeMain(fakeRun{1, 1, 0, "failure", "test=failure", ""})
	replace := func(part, reply string) func(context.Context, []string) ([]byte, error) {
		return func(ctx context.Context, args []string) ([]byte, error) {
			if strings.Contains(strings.Join(args, " ")+"$", part) {
				if reply == "" {
					return nil, errors.New("HTTP 502")
				}
				return []byte(reply), nil
			}
			return good(ctx, args)
		}
	}
	for name, fetch := range map[string]func(context.Context, []string) ([]byte, error){
		"repository unreadable":  replace("repos/o/r$", ""),
		"no default branch":      replace("repos/o/r$", `{}`),
		"runs unreadable":        replace("/actions/runs -f", ""),
		"no runs":                replace("/actions/runs -f", `{"workflow_runs":[]}`),
		"nothing has finished":   fakeMain(fakeRun{1, 2, 0, "", "", ""}, fakeRun{1, 1, 0, "cancelled", "test=cancelled", ""}),
		"run without its result": replace("/actions/runs -f", `{"workflow_runs":[{"id":1,"event":"push","workflow_id":1,"run_number":1,"status":"completed"}]}`),
		"run without a workflow": replace("/actions/runs -f", `{"workflow_runs":[{"id":1,"event":"push","run_number":1,"status":"completed","conclusion":"success"}]}`),
		"no list of runs":        replace("/actions/runs -f", `{}`),
		"daily runs unreadable":  replace("event=schedule", ""),
		"run of another event":   replace("event=schedule", `{"workflow_runs":[{"id":1,"event":"pull_request","workflow_id":1,"run_number":2,"status":"completed","conclusion":"success"}]}`),
		"jobs unreadable":        replace("/jobs?", ""),
		"no jobs list":           replace("/jobs?", `[{}]`),
		"no pages of jobs":       replace("/jobs?", `[]`),
		"job without its result": replace("/jobs?", `[{"jobs":[{"name":"test"}]}]`),
	} {
		t.Run(name, func(t *testing.T) {
			if paused, reason, err := (&brokenMainPause{repo: "o/r", fetch: fetch}).Paused(context.Background()); err == nil {
				t.Errorf("paused=%v reason=%q and no error", paused, reason)
			}
		})
	}
}
