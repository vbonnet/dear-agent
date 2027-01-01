package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeRun is one run on the branch trunk. Its result is the last of results,
// one for each attempt, and jobs has the jobs of each attempt as
// "name=conclusion" pairs. An empty result means that it hasn't finished.
type fakeRun struct {
	number   int64
	event    string // "push" when empty
	results  []string
	jobs     []string
	workflow int64 // 1 when 0
}

func once(number int64, result, jobs string) fakeRun {
	return fakeRun{number: number, results: []string{result}, jobs: []string{jobs}}
}

func (r fakeRun) on(event string) fakeRun { r.event = event; return r }

func (r fakeRun) json(id, attempt int) map[string]any {
	status, conclusion := "completed", r.results[attempt-1]
	if conclusion == "" {
		status = "in_progress"
	}
	return map[string]any{"id": id, "name": "CI", "event": cmp.Or(r.event, "push"), "workflow_id": cmp.Or(r.workflow, 1),
		"run_number": r.number, "run_attempt": attempt, "head_sha": fmt.Sprintf("c%d-0000000000", r.number),
		"status": status, "conclusion": conclusion}
}

// fakeMain answers as GitHub would for these runs, with IDs that start at 1.
// The workflows in off are turned off.
func fakeMain(runs []fakeRun, off ...int64) func(context.Context, []string) ([]byte, error) {
	return func(_ context.Context, args []string) ([]byte, error) {
		call := strings.Join(args, " ")
		if call == "api repos/o/r" {
			return []byte(`{"default_branch":"trunk"}`), nil
		}
		if len(args) > 4 && args[1] == "-X" { // the first page only
			pages, err := fakeRunList(runs, args[2:])
			if err != nil {
				return nil, err
			}
			return json.Marshal(pages[0])
		}
		if len(args) > 6 && args[3] == "-X" {
			pages, err := fakeRunList(runs, args[4:])
			if err != nil {
				return nil, err
			}
			return json.Marshal(pages)
		}
		for i, r := range runs {
			if w := cmp.Or(r.workflow, 1); call == fmt.Sprintf("api repos/o/r/actions/workflows/%d", w) {
				if slices.Contains(off, w) {
					return []byte(`{"state":"disabled_manually"}`), nil
				}
				return []byte(`{"state":"active"}`), nil
			}
			run := fmt.Sprintf("repos/o/r/actions/runs/%d", i+1)
			for n := range r.results {
				attempt := fmt.Sprintf("%s/attempts/%d", run, n+1)
				if call == "api "+attempt {
					return json.Marshal(r.json(i+1, n+1))
				}
				if call == "api --paginate --slurp "+attempt+"/jobs?per_page=100" {
					return fakeJobs(r.jobs[n])
				}
			}
		}
		return nil, errors.New("HTTP 404: " + call)
	}
}

// fakeRunList answers "GET <path> -f <field>..." with pages of at most 100 runs,
// newest first.
func fakeRunList(runs []fakeRun, args []string) ([]map[string]any, error) {
	field := map[string]string{}
	for i := 3; i < len(args); i += 2 {
		name, value, _ := strings.Cut(args[i], "=")
		field[name] = value
	}
	if args[0] != "GET" || field["branch"] != "trunk" || field["created"] != ">=2026-12-16" {
		return nil, fmt.Errorf("HTTP 422: %q", args)
	}
	list := []map[string]any{}
	for i, r := range runs {
		run := r.json(i+1, len(r.results))
		if field["event"] != run["event"] ||
			(field["status"] != "" && field["status"] != run["status"] && field["status"] != run["conclusion"]) ||
			(args[1] != "repos/o/r/actions/runs" && args[1] != fmt.Sprintf("repos/o/r/actions/workflows/%d/runs", run["workflow_id"])) {
			continue
		}
		list = append(list, run)
	}
	slices.SortFunc(list, func(a, b map[string]any) int { return cmp.Compare(b["run_number"].(int64), a["run_number"].(int64)) })
	pages := []map[string]any{}
	for page := range slices.Chunk(list, 100) {
		pages = append(pages, map[string]any{"workflow_runs": page})
	}
	if len(pages) == 0 {
		pages = append(pages, map[string]any{"workflow_runs": list})
	}
	return pages, nil
}

func fakeJobs(pairs string) ([]byte, error) {
	jobs := []map[string]string{}
	for pair := range strings.FieldsSeq(pairs) {
		name, conclusion, _ := strings.Cut(pair, "=")
		jobs = append(jobs, map[string]string{"name": name, "conclusion": conclusion})
	}
	return json.Marshal([]map[string]any{{"jobs": jobs}})
}

func pauseOn(fetch func(context.Context, []string) ([]byte, error)) *brokenMainPause {
	return &brokenMainPause{repo: "o/r", fetch: fetch, now: func() time.Time {
		return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	}}
}

// MLC-28: a job that failed on main stops the loop until the same job passes.
func TestBrokenMainPause(t *testing.T) {
	const pass, docs = "test=success gate=success", "test=skipped gate=success"
	const fail = "test=failure gate=failure"
	green, red := once(1, "success", pass), once(2, "failure", fail)
	quiet, mended := []fakeRun{green, red}, []fakeRun{green, red, once(3, "success", pass)}
	for n := range int64(150) {
		quiet = append(quiet, once(4+n, "success", docs))
		mended = append(mended, once(4+n, "success", docs))
	}
	for name, tc := range map[string]struct {
		runs []fakeRun
		want string // in the reason, or empty when the loop may go on
	}{
		"all pass":                      {[]fakeRun{green, once(2, "success", pass)}, ""},
		"the newest failed":             {[]fakeRun{green, red}, "trunk is broken: CI failed on c2-0000 (gate, test)"},
		"a scan ran out of time":        {[]fakeRun{green, once(2, "timed_out", "scan=timed_out")}, "CI failed on c2-0000 (scan)"},
		"fixed since":                   {[]fakeRun{green, red, once(3, "success", pass)}, ""},
		"fixed, listed out of order":    {[]fakeRun{once(3, "success", pass), red, green}, ""},
		"another workflow passed since": {[]fakeRun{green, red, {number: 3, results: []string{"success"}, jobs: []string{pass}, workflow: 2}}, "CI failed on c2-0000"},
		"next one unfinished":           {[]fakeRun{green, red, once(3, "", "")}, "CI failed on c2-0000"},
		"next one cancelled":            {[]fakeRun{green, red, once(3, "cancelled", "test=cancelled gate=failure")}, "CI failed on c2-0000"},
		"next one skipped the tests":    {[]fakeRun{green, red, once(3, "success", docs)}, "CI failed on c2-0000 (test)"},
		"150 merges skipped the tests":  {quiet, "CI failed on c2-0000 (test)"},
		"150 merges since the fix":      {mended, ""},
		"only one job repeated": {[]fakeRun{green, {number: 2, results: []string{"failure", "failure"}, jobs: []string{"test=failure lint=failure", "lint=failure"}},
			once(3, "success", "lint=success test=skipped")}, "CI failed on c2-0000 (test)"},
		"jobs repeated one by one": {[]fakeRun{green, {number: 2, results: []string{"failure", "failure", "cancelled"},
			jobs: []string{"test=failure lint=failure", "lint=success test=failure", "test=success"}}}, ""},
		"file broken, then a repeat cancelled": {[]fakeRun{green, {number: 2, results: []string{"startup_failure", "cancelled"}, jobs: []string{"", ""}}}, "(before any job)"},
		"fixed in a run whose other job was repeated": {[]fakeRun{green, red, {number: 3, results: []string{"failure", "failure"}, jobs: []string{"lint=failure " + pass, "lint=failure"}},
			once(4, "success", "lint=success "+docs)}, ""},
		"fixed in a run that is being repeated": {[]fakeRun{green, red, {number: 3, results: []string{"cancelled", ""}, jobs: []string{pass, ""}}}, ""},
		"failed again when it was repeated":     {[]fakeRun{green, red, {number: 3, results: []string{"failure", "failure"}, jobs: []string{"lint=failure " + pass, fail}}}, "CI failed on c3-0000 (gate, lint, test)"},
		"fixed before one that skips":           {[]fakeRun{green, red, once(3, "success", pass), once(4, "success", docs)}, ""},
		"jobs passed one after another":         {[]fakeRun{green, red, once(3, "failure", "lint=failure test=success"), once(4, "success", "lint=success gate=success")}, ""},
		"passed in a cancelled run":             {[]fakeRun{green, red, once(3, "cancelled", "test=success"), once(4, "success", docs)}, ""},
		"other job failed later":                {[]fakeRun{green, red, once(3, "failure", "lint=failure "+pass)}, "CI failed on c3-0000 (lint)"},
		"cancelled, so its gate failed":         {[]fakeRun{green, once(2, "cancelled", "test=cancelled gate=failure")}, ""},
		"only the newest unfinished":            {[]fakeRun{green, once(2, "", "")}, ""},
		"never got to a job":                    {[]fakeRun{green, once(2, "startup_failure", "")}, "CI failed on c2-0000 (before any job)"},
		"workflow file repaired":                {[]fakeRun{green, once(2, "startup_failure", ""), once(3, "success", docs)}, ""},
		"workflow file still broken":            {[]fakeRun{green, once(2, "startup_failure", ""), once(3, "cancelled", "")}, "CI failed on c2-0000 (before any job)"},
		"two jobs share a name":                 {[]fakeRun{green, once(2, "failure", "test=failure test=success")}, "(test)"},
		"second job with same name failed":      {[]fakeRun{green, once(2, "failure", "test=success test=failure")}, "(test)"},
		"running again":                         {[]fakeRun{green, {number: 2, results: []string{"failure", ""}, jobs: []string{fail, ""}}}, "CI failed on c2-0000 (gate, test)"},
		"passed when it ran again":              {[]fakeRun{green, {number: 2, results: []string{"failure", "success"}, jobs: []string{fail, pass}}}, ""},
		"repeat cancelled":                      {[]fakeRun{green, {number: 2, results: []string{"failure", "cancelled"}, jobs: []string{fail, "test=cancelled"}}}, "CI failed on c2-0000 (gate, test)"},
		"two repeats cancelled":                 {[]fakeRun{green, {number: 2, results: []string{"failure", "cancelled", "cancelled"}, jobs: []string{fail, "", ""}}}, "CI failed on c2-0000 (gate, test)"},
		"repeat passed without the job":         {[]fakeRun{green, {number: 2, results: []string{"failure", "success"}, jobs: []string{"mac=failure test=success", "test=success"}}}, ""},
		"and was cancelled when repeated again": {[]fakeRun{green, {number: 2, results: []string{"failure", "success", "cancelled"}, jobs: []string{"mac=failure test=success", "test=success", ""}}}, ""},
		"repeat of a cancelled run":             {[]fakeRun{green, {number: 2, results: []string{"cancelled", ""}, jobs: []string{"gate=failure", ""}}}, ""},
		"passed, then a repeat stopped":         {[]fakeRun{green, {number: 2, results: []string{"failure", "success", "cancelled"}, jobs: []string{fail, pass, ""}}}, ""},
		"a daily run passed since":              {[]fakeRun{green, red, once(3, "success", "renamed=success").on("schedule"), once(4, "success", docs)}, ""},
		"a person's run passed since":           {[]fakeRun{green, red, once(3, "success", pass).on("workflow_dispatch")}, ""},
		"a person's run passed with new jobs":   {[]fakeRun{green, red, once(3, "success", "renamed=success").on("workflow_dispatch")}, ""},
		"a daily run failed too":                {[]fakeRun{green, red, once(3, "failure", fail).on("schedule")}, "CI failed on c2-0000 (gate, test)"},
		"a daily run passed before":             {[]fakeRun{green, once(2, "success", pass).on("schedule"), once(3, "failure", fail)}, "CI failed on c3-0000"},
		"broken again after a daily run":        {[]fakeRun{green, red, once(3, "success", pass).on("schedule"), once(4, "failure", fail)}, "CI failed on c4-0000"},
		"only a daily run failed":               {[]fakeRun{green, once(2, "failure", fail).on("schedule")}, ""},
		"a fork's branch has the name":          {[]fakeRun{green, red, once(3, "success", pass).on("pull_request")}, "CI failed on c2-0000"},
	} {
		t.Run(name, func(t *testing.T) {
			paused, reason, err := pauseOn(fakeMain(tc.runs)).Paused(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if paused != (tc.want != "") || !strings.Contains(reason, tc.want) {
				t.Errorf("paused=%v reason=%q, want %q", paused, reason, tc.want)
			}
		})
	}
	t.Run("workflow turned off since", func(t *testing.T) {
		other := once(1, "success", pass)
		other.workflow = 2
		if paused, reason, err := pauseOn(fakeMain([]fakeRun{other, red}, 1)).Paused(context.Background()); paused || err != nil {
			t.Errorf("paused=%v reason=%q err=%v", paused, reason, err)
		}
	})
}

// An answer that is missing or incomplete is an error, which stops the loop too.
func TestBrokenMainPauseNeedsAWholeAnswer(t *testing.T) {
	runs := []fakeRun{
		once(1, "success", "test=success"),
		{number: 2, results: []string{"failure", "cancelled"}, jobs: []string{"test=failure", ""}},
		once(3, "success", "test=skipped"),
	}
	good := fakeMain(runs)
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
	if paused, _, err := pauseOn(good).Paused(context.Background()); !paused || err != nil {
		t.Fatalf("the whole answer: paused=%v err=%v", paused, err)
	}
	const oneRun = `[{"workflow_runs":[{"id":3,"event":"%s","workflow_id":%d,"run_number":3,"run_attempt":%d,"status":"completed","conclusion":"%s"}]}]`
	for name, fetch := range map[string]func(context.Context, []string) ([]byte, error){
		"repository unreadable":     replace("repos/o/r$", ""),
		"no default branch":         replace("repos/o/r$", `{}`),
		"nothing has passed":        fakeMain(runs[1:2]),
		"passed runs unreadable":    replace("status=success", ""),
		"failed runs unreadable":    replace("status=failure", ""),
		"cancelled runs unreadable": replace("status=cancelled", ""),
		"no list of runs":           replace("status=failure", `[{}]`),
		"no pages of runs":          replace("status=failure", `[]`),
		"run without its result":    replace("status=failure", fmt.Sprintf(oneRun, "push", 1, 1, "")),
		"run without a workflow":    replace("status=failure", fmt.Sprintf(oneRun, "push", 0, 1, "failure")),
		"run without its attempt":   replace("status=failure", fmt.Sprintf(oneRun, "push", 1, 0, "failure")),
		"run of another event":      replace("event=schedule", fmt.Sprintf(oneRun, "pull_request", 1, 1, "success")),
		"daily runs unreadable":     replace("event=schedule", ""),
		"attempt unreadable":        replace("/attempts/1$", ""),
		"attempt without a result":  replace("/attempts/1$", `{"id":2,"conclusion":null}`),
		"reply for another run":     replace("/attempts/1$", `{"id":9,"conclusion":"success"}`),
		"failed jobs unreadable":    replace("/attempts/1/jobs?", ""),
		"later jobs unreadable":     replace("/runs/3/attempts/1/jobs?", ""),
		"no jobs list":              replace("/jobs?", `[{}]`),
		"no pages of jobs":          replace("/jobs?", `[]`),
		"job without its result":    replace("/jobs?", `[{"jobs":[{"name":"test"}]}]`),
	} {
		t.Run(name, func(t *testing.T) {
			if paused, reason, err := pauseOn(fetch).Paused(context.Background()); err == nil {
				t.Errorf("paused=%v reason=%q and no error", paused, reason)
			}
		})
	}
	for _, reply := range []string{"", `{}`, `{"state":"unknown"}`} {
		if paused, _, err := pauseOn(replace("/workflows/1$", reply)).Paused(context.Background()); !paused || err != nil {
			t.Errorf("workflow reply %q: paused=%v err=%v, want failure to stand", reply, paused, err)
		}
	}
}

// healthyMainReplies has what a loop asks about the checks of main when all of
// them pass.
func healthyMainReplies(repo string) map[string]string {
	replies := map[string]string{"api repos/" + repo: `{"default_branch":"main"}`}
	for _, now := range []time.Time{time.Now(), time.Now().Add(time.Hour)} {
		since := now.Add(-lookBack).UTC().Format(time.DateOnly)
		list := func(options, limit, status string) string {
			return fmt.Sprintf("api %s-X GET repos/%s/actions/runs -f branch=main -f event=push -f per_page=%s -f created=>=%s -f status=%s",
				options, repo, limit, since, status)
		}
		replies[list("", "1", "success")] = `{"workflow_runs":[{"id":1,"name":"CI","event":"push","workflow_id":9,
			"run_number":1,"run_attempt":1,"head_sha":"abc","status":"completed","conclusion":"success"}]}`
		for _, status := range slices.Concat(failedStatuses, unsettledStatuses) {
			replies[list("--paginate --slurp ", "100", status)] = `[{"workflow_runs":[]}]`
		}
	}
	return replies
}
