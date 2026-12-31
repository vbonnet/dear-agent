package safegit

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	cloudHead = "1111111111111111111111111111111111111111"
	cloudBase = "2222222222222222222222222222222222222222"
)

// cloudGH puts a gh on PATH that behaves like one in a cloud session: it
// answers the REST endpoints in replies and refuses everything else, `gh pr`
// and GraphQL included. It returns the path of its call log.
func cloudGH(t *testing.T, replies map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "with space")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var script strings.Builder
	fmt.Fprintf(&script, "#!/bin/sh\nprintf '%%s\\n' \"$*\" >> '%s/log'\ncase \"$*\" in\n", dir)
	i := 0
	for call, reply := range replies {
		file := filepath.Join(dir, fmt.Sprintf("reply-%d", i))
		if err := os.WriteFile(file, []byte(reply), 0o600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&script, "  %q) cat '%s' ;;\n", call, file)
		i++
	}
	script.WriteString("  *) echo \"HTTP 403: refused: $*\" >&2; exit 1 ;;\nesac\n")
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script.String()), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(cloudSessionEnv, "true")
	return filepath.Join(dir, "log")
}

const (
	callPull     = "api repos/o/r/pulls/7"
	callCommits  = "api --paginate --slurp repos/o/r/pulls/7/commits?per_page=100"
	callReviews  = "api --paginate --slurp repos/o/r/pulls/7/reviews?per_page=100"
	callComments = "api --paginate --slurp repos/o/r/pulls/7/comments?per_page=100"
	callThreads  = "api repos/o/r/pulls/7/ccr/review_threads"
	callRules    = "api --paginate --slurp repos/o/r/rules/branches/main?per_page=100"
	callBranch   = "api repos/o/r/branches/main"
	callRuns     = "api --paginate --slurp repos/o/r/commits/" + cloudHead + "/check-runs?filter=latest&per_page=100"
	callActions  = "api --paginate --slurp repos/o/r/actions/runs?head_sha=" + cloudHead + "&per_page=100"
	callStatuses = "api --paginate --slurp repos/o/r/commits/" + cloudHead + "/status?per_page=100"
	callBaseRef  = "api repos/o/r/git/ref/heads%2Fmain"
	callCompare  = "api repos/o/r/compare/" + cloudBase + "..." + cloudHead
	callMerge    = "api -X PUT repos/o/r/pulls/7/merge -f merge_method=squash -f sha=" + cloudHead
)

func cloudPull(state, mergeState string, merged bool) string {
	return fmt.Sprintf(`{"number":7,"title":"T","html_url":"https://github.com/o/r/pull/7","state":%q,"merged":%t,
		"draft":false,"mergeable":true,"mergeable_state":%q,"base":{"ref":"main"},
		"head":{"ref":"no-such-local-branch","sha":%q,"repo":{"name":"r","owner":{"login":"o"}}}}`,
		state, merged, mergeState, cloudHead)
}

// cloudReplies is a pull request that passes every gate.
func cloudReplies() map[string]string {
	return map[string]string{
		callPull:     cloudPull("open", "clean", false),
		callCommits:  `[[{"sha":"` + cloudHead + `","commit":{"committer":{"date":"2026-01-01T00:00:00Z"}}}]]`,
		callReviews:  `[[]]`,
		callComments: `[[{"id":1,"body":"fix this","user":{"login":"reviewer"}},{"id":2,"body":"done","in_reply_to_id":1,"user":{"login":"author"}}]]`,
		callThreads:  `[{"resolved":true,"outdated":false,"path":"a.go","comment_ids":[1,2]}]`,
		callRules:    `[[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"Build","integration_id":15368}]}}]]`,
		callBranch:   `{"name":"main","protected":true,"protection":{"enabled":false,"required_status_checks":{"enforcement_level":"off","contexts":[],"checks":[]}}}`,
		callRuns:     cloudRuns(1, `{"name":"Build","status":"completed","conclusion":"success","app":{"id":15368},"check_suite":{"id":1}}`),
		callActions:  `[{"total_count":2,"workflow_runs":[{"workflow_id":9,"run_number":1,"event":"pull_request","check_suite_id":1},{"workflow_id":8,"run_number":3,"event":"pull_request","check_suite_id":3}]}]`,
		callStatuses: `[{"total_count":0,"statuses":[]}]`,
		callBaseRef:  `{"ref":"refs/heads/main","object":{"sha":"` + cloudBase + `","type":"commit"}}`,
		callCompare:  `{"status":"ahead","base_commit":{"sha":"` + cloudBase + `"},"merge_base_commit":{"sha":"` + cloudBase + `"}}`,
	}
}

func cloudRuns(total int, runs ...string) string {
	return fmt.Sprintf(`[{"total_count":%d,"check_runs":[%s]}]`, total, strings.Join(runs, ","))
}

func cloudDryRun(t *testing.T, change func(map[string]string)) error {
	t.Helper()
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	replies := cloudReplies()
	if change != nil {
		change(replies)
	}
	cloudGH(t, replies)
	return SafeMergeContext(context.Background(), MergeConfig{PRNumber: 7, Repo: "o/r", DryRun: true})
}

// Every gate has to hold in a cloud session, and has to block when its answer
// is missing or incomplete rather than read an omission as a pass.
func TestCloudGates(t *testing.T) {
	build := func(suite int, conclusion, started string) string {
		return fmt.Sprintf(`{"name":"Build","status":"completed","conclusion":%q,"started_at":%q,"app":{"id":15368},"check_suite":{"id":%d}}`,
			conclusion, started, suite)
	}
	const early, late = "2026-01-01T00:00:00Z", "2026-01-01T01:00:00Z"
	set := func(call, reply string) func(map[string]string) {
		return func(r map[string]string) { r[call] = reply }
	}
	// twice has the workflow of suite 1 run again, as suite 2.
	twice := func(runs ...string) func(map[string]string) {
		return func(r map[string]string) {
			r[callRuns] = cloudRuns(len(runs), runs...)
			r[callActions] = `[{"total_count":2,"workflow_runs":[{"workflow_id":9,"run_number":1,"event":"pull_request","check_suite_id":1},{"workflow_id":9,"run_number":2,"event":"pull_request","check_suite_id":2}]}]`
		}
	}
	classic := func(protection string) func(map[string]string) {
		return set(callBranch, `{"name":"main","protection":`+protection+`}`)
	}
	tests := []struct {
		name   string
		change func(map[string]string)
		want   string // empty when every gate passes
	}{
		{"everything passes", nil, ""},
		{"only an informational check fails", set(callPull, cloudPull("open", "unstable", false)), ""},

		{"merged", set(callPull, cloudPull("closed", "unknown", true)), "is MERGED"},
		{"closed", set(callPull, cloudPull("closed", "clean", false)), "is CLOSED"},
		{"conflicts", set(callPull, cloudPull("open", "dirty", false)), "CONFLICTS"},
		{"draft", set(callPull, strings.Replace(cloudPull("open", "draft", false), `"draft":false`, `"draft":true`, 1)), "DRAFT"},
		{"reply for another pull request", set(callPull, strings.Replace(cloudPull("open", "clean", false), `"number":7`, `"number":8`, 1)), "not that pull request"},
		{"a pull request that does not say whether it is a draft", set(callPull, strings.Replace(cloudPull("open", "clean", false), `"draft":false,`, "", 1)), "missing its state, draft flag, merge state or base"},
		{"a pull request without its merge state", set(callPull, strings.Replace(cloudPull("open", "clean", false), `"mergeable_state":"clean",`, "", 1)), "missing its state, draft flag, merge state or base"},
		{"GitHub blocks for a reason of its own", set(callPull, cloudPull("open", "blocked", false)), "provider-agreement gate"},
		{"GitHub has not decided", set(callPull, cloudPull("open", "unknown", false)), "provider-agreement gate"},

		{"required check failed", set(callRuns, cloudRuns(1, build(1, "failure", early))), "checks failed: Build"},
		{"required check cancelled", set(callRuns, cloudRuns(1, build(1, "cancelled", early))), "checks failed: Build"},
		{"required check missing", set(callRuns, cloudRuns(0)), "checks still pending: Build"},
		{"required check running", set(callRuns, cloudRuns(1, `{"name":"Build","status":"in_progress","conclusion":null,"app":{"id":15368},"check_suite":{"id":1}}`)), "checks still pending: Build"},
		{"another app's check of the same name", set(callRuns, cloudRuns(1, `{"name":"Build","status":"completed","conclusion":"success","app":{"id":1},"check_suite":{"id":1}}`)), "checks still pending: Build"},
		{"a status does not answer for an app", func(r map[string]string) {
			r[callRuns] = cloudRuns(0)
			r[callStatuses] = `[{"total_count":1,"statuses":[{"context":"Build","state":"success"}]}]`
		}, "checks still pending: Build"},
		{"a rerun replaces the failure", twice(build(1, "failure", early), build(2, "success", late)), ""},
		{"a rerun that fails replaces the pass", twice(build(2, "failure", late), build(1, "success", early)), "checks failed: Build"},
		{"a rerun still going", twice(build(1, "success", late), `{"name":"Build","status":"queued","conclusion":null,"app":{"id":15368},"check_suite":{"id":2}}`), "checks still pending: Build"},
		{"a rerun that has not come to the check yet", twice(build(1, "success", early)), "checks still pending: Build"},
		{"a run by hand does not count", set(callActions, `[{"total_count":1,"workflow_runs":[{"workflow_id":9,"run_number":1,"event":"workflow_dispatch","check_suite_id":1}]}]`), "checks still pending: Build"},
		{"another workflow's failure is not a rerun", set(callRuns, cloudRuns(2, build(3, "failure", early), build(1, "success", late))), "checks failed: Build"},
		{"an unlisted suite's failure is not a rerun", set(callRuns, cloudRuns(2, build(99, "failure", early), build(1, "success", late))), "checks failed: Build"},
		{"a count below zero", func(r map[string]string) {
			r[callRules], r[callRuns] = `[[]]`, cloudRuns(-1)
			r[callStatuses] = `[{"total_count":1,"statuses":[{"context":"Build","state":"success"}]}]`
		}, "page 1 counts -1 entries"},
		{"check runs cut short", set(callRuns, cloudRuns(2, build(1, "success", early))), "got 1 of 2"},
		{"no required checks and an answer without check runs", func(r map[string]string) {
			r[callRules], r[callRuns] = `[[]]`, `[{}]`
			r[callStatuses] = `[{"total_count":1,"statuses":[{"context":"Build","state":"success"}]}]`
		}, "missing its count or its list"},
		{"no required checks and an answer without statuses", func(r map[string]string) {
			r[callRules], r[callStatuses] = `[[]]`, `[null]`
		}, "missing its count or its list"},
		{"a check run without its status", set(callRuns, cloudRuns(1, `{"name":"Build"}`)), "missing its name, status or suite"},
		{"a check run without its suite", set(callRuns, cloudRuns(1, `{"name":"Build","status":"completed","conclusion":"success","app":{"id":15368}}`)), "missing its name, status or suite"},
		{"a completed check with a null conclusion", set(callRuns, cloudRuns(1, `{"name":"Build","status":"completed","conclusion":null,"app":{"id":15368},"check_suite":{"id":1}}`)), "completed without a conclusion"},
		{"a completed check with an empty conclusion", set(callRuns, cloudRuns(1, build(1, "", early))), "completed without a conclusion"},
		{"two jobs with no telling which is newer", set(callRuns, cloudRuns(2, build(1, "success", early), build(1, "failure", early))), "checks failed: Build"},
		{"the same two the other way round", set(callRuns, cloudRuns(2, build(1, "failure", early), build(1, "success", early))), "checks failed: Build"},
		{"a rule without its type", set(callRules, `[[{}]]`), "missing its type"},
		{"a status without its state", set(callStatuses, `[{"total_count":1,"statuses":[{"context":"x"}]}]`), "missing its context or state"},
		{"workflow runs over two pages", func(r map[string]string) {
			r[callRuns] = cloudRuns(2, build(1, "failure", early), build(2, "success", late))
			r[callActions] = `[{"total_count":2,"workflow_runs":[{"workflow_id":9,"run_number":1,"event":"pull_request","check_suite_id":1}]},{"total_count":2,"workflow_runs":[{"workflow_id":9,"run_number":2,"event":"pull_request","check_suite_id":2}]}]`
		}, ""},
		{"a workflow run without its workflow", set(callActions, `[{"total_count":1,"workflow_runs":[{"run_number":1,"event":"pull_request","check_suite_id":1}]}]`), "missing its workflow, event, suite or number"},
		{"a workflow run without its event", set(callActions, `[{"total_count":1,"workflow_runs":[{"workflow_id":9,"check_suite_id":1}]}]`), "missing its workflow, event, suite or number"},
		{"a workflow run without its suite", set(callActions, `[{"total_count":1,"workflow_runs":[{"workflow_id":9,"event":"pull_request"}]}]`), "missing its workflow, event, suite or number"},
		{"a workflow run without its number", set(callActions, `[{"total_count":1,"workflow_runs":[{"workflow_id":9,"event":"pull_request","check_suite_id":1}]}]`), "missing its workflow, event, suite or number"},
		{"a suite listed twice", set(callActions, `[{"total_count":2,"workflow_runs":[{"workflow_id":9,"run_number":1,"event":"push","check_suite_id":1},{"workflow_id":9,"run_number":1,"event":"push","check_suite_id":1}]}]`), ""},
		{"another event's failure is not a rerun", func(r map[string]string) {
			r[callRuns] = cloudRuns(2, build(1, "failure", early), build(2, "success", late))
			r[callActions] = `[{"total_count":2,"workflow_runs":[{"workflow_id":9,"run_number":1,"event":"push","check_suite_id":1},{"workflow_id":9,"run_number":2,"event":"pull_request","check_suite_id":2}]}]`
		}, "checks failed: Build"},
		{"a status answers for no app in particular", func(r map[string]string) {
			r[callRules] = `[[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"Deploy"}]}}]]`
			r[callStatuses] = `[{"total_count":1,"statuses":[{"context":"Deploy","state":"success"}]}]`
		}, ""},
		{"a status that fails", func(r map[string]string) {
			r[callRules] = `[[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"Deploy"}]}}]]`
			r[callStatuses] = `[{"total_count":1,"statuses":[{"context":"Deploy","state":"failure"}]}]`
		}, "checks failed: Deploy"},
		{"a suite of two workflows", set(callActions, `[{"total_count":2,"workflow_runs":[{"workflow_id":9,"run_number":1,"event":"push","check_suite_id":1},{"workflow_id":8,"run_number":1,"event":"push","check_suite_id":1}]}]`), "suite 1 belongs to both"},
		{"a suite of two workflows, the other way round", set(callActions, `[{"total_count":2,"workflow_runs":[{"workflow_id":8,"run_number":1,"event":"push","check_suite_id":1},{"workflow_id":9,"run_number":1,"event":"push","check_suite_id":1}]}]`), "suite 1 belongs to both"},
		{"a suite of two events", set(callActions, `[{"total_count":2,"workflow_runs":[{"workflow_id":9,"run_number":1,"event":"push","check_suite_id":1},{"workflow_id":9,"run_number":1,"event":"pull_request","check_suite_id":1}]}]`), "suite 1 belongs to both"},
		{"workflow runs cut short", set(callActions, `[{"total_count":3,"workflow_runs":[{"workflow_id":9,"run_number":1,"event":"pull_request","check_suite_id":1}]},{"total_count":3,"workflow_runs":[]}]`), "listing workflow runs: got 1 of 3"},
		{"a base with a slash", func(r map[string]string) {
			for _, call := range []string{callPull, callRules, callBranch, callBaseRef} {
				reply := r[call]
				delete(r, call)
				reply = strings.NewReplacer(`"ref":"main"`, `"ref":"release/v1"`, `"name":"main"`, `"name":"release/v1"`, "refs/heads/main", "refs/heads/release/v1").Replace(reply)
				r[strings.NewReplacer("branches/main", "branches/release%2Fv1", "heads%2Fmain", "heads%2Frelease%2Fv1").Replace(call)] = reply
			}
		}, ""},
		{"statuses cut short", set(callStatuses, `[{"total_count":3,"statuses":[]}]`), "got 0 of 3"},

		{"classic protection adds a check", classic(`{"enabled":true,"required_status_checks":{"enforcement_level":"non_admins","contexts":["Lint"],"checks":[{"context":"Lint","app_id":null}]}}`), "checks still pending: Lint"},
		{"classic protection without checks", classic(`{"enabled":true,"required_status_checks":{"enforcement_level":"off","contexts":[],"checks":[]}}`), ""},
		{"classic protection of another branch", set(callBranch, `{"name":"release","protection":{"enabled":false}}`), "does not say whether"},
		{"classic protection not stated", set(callBranch, `{"name":"main"}`), "does not say whether"},
		{"classic protection without its checks", classic(`{"enabled":true}`), "required checks are missing"},

		{"no comments and no threads", func(r map[string]string) {
			r[callComments], r[callThreads] = `[[]]`, `[]`
		}, ""},
		{"open thread", set(callThreads, `[{"resolved":false,"outdated":true,"path":"a.go","comment_ids":[1,2]}]`), `@reviewer (outdated): "fix this" [rest/o/r/7/1]`},
		{"thread left out", set(callThreads, `[]`), "comment 1 is in a thread the list leaves out"},
		{"thread whose opening comment is missing", set(callThreads, `[{"resolved":true,"path":"a.go","comment_ids":[9]},{"resolved":true,"path":"a.go","comment_ids":[1,2]}]`), "comment 9 opens a thread but is not among the comments"},
		{"thread that does not say", set(callThreads, `[{"path":"a.go","comment_ids":[1,2]}]`), "does not say whether it is resolved"},
		{"thread without comments", set(callThreads, `[{"resolved":true,"path":"a.go","comment_ids":[]}]`), "names no comments"},

		{"new commit", set(callCommits, `[[{"sha":"`+cloudHead+`","commit":{"committer":{"date":"`+time.Now().UTC().Format(time.RFC3339)+`"}}}]]`), "soak gate"},
		{"GitHub says mergeable with hooks", set(callPull, cloudPull("open", "has_hooks", false)), ""},
		{"GitHub says behind and it is", func(r map[string]string) {
			r[callPull] = cloudPull("open", "behind", false)
			r[callCompare] = `{"status":"diverged","base_commit":{"sha":"` + cloudBase + `"},"merge_base_commit":{"sha":"` + cloudHead + `"}}`
		}, "base-freshness gate"},
		{"base moved on", set(callCompare, `{"status":"diverged","base_commit":{"sha":"`+cloudBase+`"},"merge_base_commit":{"sha":"`+cloudHead+`"}}`), "does not contain live base"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := cloudDryRun(t, tc.change)
			if tc.want == "" && err != nil {
				t.Fatalf("err = %v, want every gate to pass", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	for _, call := range []string{callPull, callCommits, callComments, callThreads, callRules, callBranch, callRuns, callActions, callStatuses, callBaseRef, callCompare} {
		t.Run("refused "+call, func(t *testing.T) {
			if err := cloudDryRun(t, func(r map[string]string) { delete(r, call) }); err == nil {
				t.Fatal("the gates passed without this answer")
			}
		})
		for _, empty := range []string{"null", "{}", "[]", "[null]", "[{}]"} {
			t.Run(empty+" from "+call, func(t *testing.T) {
				if err := cloudDryRun(t, set(call, empty)); err == nil {
					t.Fatal("the gates passed on an answer that says nothing")
				}
			})
		}
	}
}

// The soak gate may only date the head from a list that has it.
func TestCloudSoakInputs(t *testing.T) {
	commit := func(sha, date string) string {
		return `[[{"sha":"` + sha + `","commit":{"committer":{"date":"` + date + `"}}}]]`
	}
	head := commit(cloudHead, "2026-01-01T00:00:00Z")
	for reply, want := range map[string]string{
		head: "",
		commit(cloudHead, time.Now().UTC().Format(time.RFC3339)): "s old",
		commit(cloudBase, "2026-01-01T00:00:00Z"):                "no entry for head",
		// Over two pages, with the head on the second.
		`[[{"sha":"` + cloudBase + `","commit":{"committer":{"date":"2026-01-01T00:00:00Z"}}}],` + head[1:]: "",
		// A head that is fine beside an entry that is not.
		strings.TrimSuffix(head, "]]") + `,null]]`:                        "missing its SHA or date",
		strings.TrimSuffix(head, "]]") + `,{"sha":"` + cloudBase + `"}]]`: "missing its SHA or date",
		"null": "no pages", "[]": "no pages", "[null]": "has no list", "[[]]": "no entry for head",
	} {
		replies := cloudReplies()
		replies[callCommits] = reply
		cloudGH(t, replies)
		err := checkSoak(7, "o/r", time.Now())
		if (err == nil) != (want == "") || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("commits %s: err = %v, want %q", reply, err, want)
		}
	}
}

// The merge has to be the REST one, pinned to the head the gates saw.
func TestCloudMergeUsesPinnedREST(t *testing.T) {
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	replies := cloudReplies()
	log := cloudGH(t, replies)
	// The pull request reads as merged once the merge has been requested.
	gh := filepath.Join(filepath.Dir(log), "gh")
	script, err := os.ReadFile(gh)
	if err != nil {
		t.Fatal(err)
	}
	merged := filepath.Join(filepath.Dir(log), "merged")
	if err := os.WriteFile(merged, []byte(cloudPull("closed", "unknown", true)), 0o600); err != nil {
		t.Fatal(err)
	}
	patched := strings.Replace(string(script), "case \"$*\" in\n", fmt.Sprintf(
		"if [ \"$*\" = %q ]; then touch '%[2]s.done'; exit 0; fi\nif [ -e '%[2]s.done' ] && [ \"$*\" = %q ]; then cat '%[2]s'; exit 0; fi\ncase \"$*\" in\n",
		callMerge, merged, callPull), 1)
	if err := os.WriteFile(gh, []byte(patched), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := SafeMergeContext(context.Background(), MergeConfig{
		PRNumber: 7, Repo: "o/r", WatchTimeout: 10 * time.Second, WatchInterval: time.Millisecond,
	}); err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(calls), callMerge+"\n"); got != 1 {
		t.Fatalf("requested the merge %d times, want once:\n%s", got, calls)
	}
}

// A stacked pull request keeps the asynchronous route in a cloud session too,
// since GitHub refuses any other for it.
func TestCloudMergeTransport(t *testing.T) {
	t.Setenv(cloudSessionEnv, "true")
	for _, tc := range []struct {
		stack, name, route string
	}{
		{"", "REST merge", "repos/o/r/pulls/7/merge"},
		{`"stack":{"number":1},`, "asynchronous REST merge", "repos/o/r/pulls/7/merge-async"},
	} {
		replies := cloudReplies()
		replies[callPull] = strings.Replace(replies[callPull], `"number":7,`, `"number":7,`+tc.stack, 1)
		cloudGH(t, replies)
		stackNumber, err := resolveMergeTransport(context.Background(), 7, "o/r")
		if err != nil {
			t.Fatal(err)
		}
		stacked := stackNumber != 0
		args := mergeArgsForTransport(stacked, 7, "o/r", cloudHead)
		if got := transportName(stacked); got != tc.name || !slices.Contains(args, tc.route) || !slices.Contains(args, "sha="+cloudHead) {
			t.Errorf("stack %q merges by %q with %q, want %q through %s", tc.stack, got, args, tc.name, tc.route)
		}
	}
}

func TestBuildRESTMergeArgsNeedsHead(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("built a merge that is not pinned to a head")
		}
	}()
	BuildRESTMergeArgs(7, "o/r", "")
}

// The raw resolve route skips the evidence resolve-review-threads checks, so
// the guidance must send the caller to that tool and never to the route.
func TestCloudThreadGuidanceKeepsTheWrapper(t *testing.T) {
	t.Setenv(cloudSessionEnv, "true")
	got := threadRemediationGuidance("o/r", 7)
	if !strings.Contains(got, "resolve-review-threads resolve-all o r 7") {
		t.Errorf("guidance does not name the sanctioned tool: %s", got)
	}
	if strings.Contains(got, "gh api") || strings.Contains(got, "/resolve\n") {
		t.Errorf("guidance reconstructs the tool's raw call: %s", got)
	}
	if strings.Contains(got, "GraphQL") || strings.Contains(got, "another machine") {
		t.Errorf("guidance sends the reader to another machine, and the tool works here: %s", got)
	}
}

// What counts among the runs of one check may not depend on their order.
func TestLatestChecksInAnyOrder(t *testing.T) {
	at := func(state string, hour int) restCheck {
		check := restCheck{Name: "Build", State: state, source: "workflow 9 on pull_request", completed: state != "QUEUED" && state != "IN_PROGRESS"}
		if hour > 0 {
			check.started = time.Date(2026, 1, 1, hour, 0, 0, 0, time.UTC)
		}
		return check
	}
	for _, tc := range []struct {
		name string
		runs []restCheck
		want string
	}{
		{"a newer pass after a tie", []restCheck{at("FAILURE", 1), at("FAILURE", 1), at("SUCCESS", 2)}, "SUCCESS"},
		{"a rerun going after a tie", []restCheck{at("FAILURE", 1), at("SUCCESS", 1), at("QUEUED", 0)}, "QUEUED"},
		{"two reruns going", []restCheck{at("FAILURE", 1), at("QUEUED", 0), at("IN_PROGRESS", 2)}, "IN_PROGRESS QUEUED"},
		{"a tie for the newest", []restCheck{at("CANCELLED", 1), at("FAILURE", 2), at("SUCCESS", 2)}, "FAILURE SUCCESS"},
		{"a run without a start time", []restCheck{at("CANCELLED", 1), at("FAILURE", 0), at("SUCCESS", 2)}, "FAILURE SUCCESS"},
	} {
		for _, order := range [][3]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
			var states []string
			for _, check := range latestChecks([]restCheck{tc.runs[order[0]], tc.runs[order[1]], tc.runs[order[2]]}) {
				states = append(states, check.State)
			}
			slices.Sort(states)
			if got := strings.Join(states, " "); got != tc.want {
				t.Errorf("%s, order %v: kept %q, want %q", tc.name, order, got, tc.want)
			}
		}
	}
}

// A job of a replaced workflow run may still wait, or start after the newer
// run's. The newer run's result counts either way.
func TestReplacedRunHidesNothing(t *testing.T) {
	early, late := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	want := requiredCheckIdentity{Context: "Build"}
	for _, state := range []string{"SUCCESS", "FAILURE"} {
		current := restCheck{Name: "Build", State: state, source: "workflow 9 on pull_request", completed: true, started: early}
		for name, old := range map[string]restCheck{
			"waiting":        {Name: "Build", State: "QUEUED", source: current.source, replaced: true},
			"started later":  {Name: "Build", State: "CANCELLED", source: current.source, replaced: true, completed: true, started: late},
			"without a time": {Name: "Build", State: "FAILURE", source: current.source, replaced: true, completed: true},
		} {
			for _, runs := range [][]restCheck{{old, current}, {current, old}} {
				got := latestChecks(runs)
				if len(got) != 1 || got[0].State != state || !got[0].satisfies(want) {
					t.Errorf("%s beside %s: kept %+v, want only the newer run", name, state, got)
				}
			}
		}
	}
}

func TestRESTReadersCheckTheRepository(t *testing.T) {
	cloudGH(t, cloudReplies())
	for _, repo := range []string{"o", "o/..", "../r", "o/r/x"} {
		if _, err := restReadPull(context.Background(), 7, repo); err == nil || !strings.Contains(err.Error(), "repo") {
			t.Errorf("restReadPull(%q) = %v, want the name refused", repo, err)
		}
		if _, err := restReviewThreads(context.Background(), 7, repo); err == nil || !strings.Contains(err.Error(), "repo") {
			t.Errorf("restReviewThreads(%q) = %v, want the name refused", repo, err)
		}
		if _, err := restClassicRequiredChecks(context.Background(), repo, "main"); err == nil || !strings.Contains(err.Error(), "repo") {
			t.Errorf("restClassicRequiredChecks(%q) = %v, want the name refused", repo, err)
		}
	}
}

// REST says some things in its own way, and leaves out the repository of a
// deleted fork.
func TestCloudPRViewTranslates(t *testing.T) {
	for _, tc := range []struct{ old, new, field, want string }{
		{`"mergeable":true`, `"mergeable":null`, "mergeable", `{"mergeable":"UNKNOWN"}`},
		{`"mergeable":true`, `"mergeable":false`, "mergeable", `{"mergeable":"CONFLICTING"}`},
		{`"repo":{"name":"r","owner":{"login":"o"}}`, `"repo":null`, "headRepository,headRepositoryOwner", `{"headRepository":{"name":""},"headRepositoryOwner":{"login":""}}`},
	} {
		replies := cloudReplies()
		replies[callPull] = strings.Replace(replies[callPull], tc.old, tc.new, 1)
		cloudGH(t, replies)
		if got, err := prViewJSON(context.Background(), 7, "o/r", tc.field); err != nil || string(got) != tc.want {
			t.Errorf("%s: prViewJSON() = %s, %v, want %s", tc.new, got, err, tc.want)
		}
	}
	const base, fields = `"base":{"ref":"main"}`, "author,isCrossRepository,labels"
	for name, tc := range map[string]struct{ base, head, more, want string }{
		"own branch": {`{"full_name":"o/r"}`, `"full_name":"O/r",`, `"labels":[{"name":"needs-human"}],"user":{"login":"o","type":"User"},`,
			`{"author":{"login":"o"},"isCrossRepository":false,"labels":[{"name":"needs-human"}]}`},
		"bot": {`{"full_name":"o/r"}`, `"full_name":"o/r",`, `"labels":[],"user":{"login":"dependabot[bot]","type":"Bot"},`,
			`{"author":{"login":"app/dependabot"},"isCrossRepository":false,"labels":[]}`},
		"fork":                 {`{"full_name":"o/r"}`, `"full_name":"x/r",`, `"labels":[],`, `{"author":{"login":""},"isCrossRepository":true,"labels":[]}`},
		"head without a name":  {`{"full_name":"o/r"}`, ``, `"labels":[],`, `{"author":{"login":""},"isCrossRepository":true,"labels":[]}`},
		"base without a name":  {`null`, `"full_name":"o/r",`, `"labels":[],`, `{"author":{"login":""},"isCrossRepository":true,"labels":[]}`},
		"no labels":            {`{"full_name":"o/r"}`, `"full_name":"o/r",`, ``, ""},
		"a label with no name": {`{"full_name":"o/r"}`, `"full_name":"o/r",`, `"labels":[{}],`, ""},
	} {
		replies := cloudReplies()
		replies[callPull] = strings.NewReplacer(base, tc.more+`"base":{"ref":"main","repo":`+tc.base+`}`,
			`"repo":{"name":"r"`, `"repo":{`+tc.head+`"name":"r"`).Replace(replies[callPull])
		cloudGH(t, replies)
		got, err := CloudPRView(context.Background(), 7, "o/r", fields)
		if string(got) != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("%s: CloudPRView() = %s, %v, want %s", name, got, err, tc.want)
		}
	}
	replies := cloudReplies()
	replies[callReviews] = `[[{"user":{"login":"a"},"state":"APPROVED","submitted_at":"2026-01-01T00:00:00Z"}],[{"user":{"login":"b"},"state":"COMMENTED","submitted_at":"2026-01-02T00:00:00Z"}]]`
	cloudGH(t, replies)
	var got reviewerView
	if view, err := prViewJSON(context.Background(), 7, "o/r", "reviews"); err != nil || json.Unmarshal(view, &got) != nil || len(got.Reviews) != 2 {
		t.Errorf("reviews over two pages = %s, %v, want both", view, err)
	}
}

func TestCloudPRViewRefusedReads(t *testing.T) {
	for field, call := range map[string]string{"state": callPull, "commits": callCommits, "reviews": callReviews} {
		replies := cloudReplies()
		delete(replies, call)
		cloudGH(t, replies)
		if view, err := prViewJSON(context.Background(), 7, "o/r", field); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
			t.Errorf("%s without an answer = %s, %v, want GitHub's refusal", field, view, err)
		}
	}
}

// Only the marker a cloud session sets changes the route.
func TestPRViewKeepsCLIElsewhere(t *testing.T) {
	for _, marker := range []string{"", "false", "1"} {
		log := cloudGH(t, map[string]string{"pr view 7 --repo o/r --json state": `{"state":"OPEN"}`})
		t.Setenv(cloudSessionEnv, marker)
		if view, err := prViewJSON(context.Background(), 7, "o/r", "state"); err != nil || string(view) != `{"state":"OPEN"}` {
			calls, _ := os.ReadFile(log)
			t.Errorf("marker %q: view = %s, %v after %s", marker, view, err, calls)
		}
	}
}

func TestCloudPRViewRefusesUnknownField(t *testing.T) {
	cloudGH(t, cloudReplies())
	if out, err := prViewJSON(context.Background(), 7, "o/r", "state,autoMergeRequest"); err == nil {
		t.Fatalf("prViewJSON() = %s, want an error for a field REST does not answer", out)
	}
}

// The expected-reviewer gate and the flake valve are off in this repository
// but on elsewhere, so their inputs are checked too.
func TestCloudReviewerAndFlakeInputs(t *testing.T) {
	replies := cloudReplies()
	replies[callReviews] = `[[{"user":{"login":"bot[bot]"},"state":"COMMENTED","submitted_at":"2026-01-02T00:00:00Z"},{"user":{"login":"late"},"state":"PENDING"}]]`
	replies[callRuns] = cloudRuns(1, `{"name":"Build","status":"completed","conclusion":"failure","details_url":"https://github.com/o/r/actions/runs/42/job/1","app":{"id":15368},"check_suite":{"id":1}}`)
	cloudGH(t, replies)
	if err := checkExpectedReviewers(7, "o/r", []ExpectedReviewer{{Login: "bot", RequireNewerThanPush: true}}, time.Now()); err != nil {
		t.Fatalf("a submitted review did not count: %v", err)
	}
	view, err := prViewJSON(context.Background(), 7, "o/r", "reviews")
	if err != nil {
		t.Fatal(err)
	}
	var got reviewerView
	if err := json.Unmarshal(view, &got); err != nil || len(got.Reviews) != 1 {
		t.Fatalf("reviews = %+v, err = %v, want only the submitted one", got.Reviews, err)
	}
	for _, reply := range []string{"null", "[]", "[null]", "[[null]]", "[[{}]]", `[[{"user":{"login":"bot"},"state":"APPROVED"}]]`,
		`[[{"user":{"login":"bot"},"state":"APPROVED","submitted_at":"0001-01-01T00:00:00Z"}]]`} {
		replies[callReviews] = reply
		cloudGH(t, replies)
		if view, err := prViewJSON(context.Background(), 7, "o/r", "reviews"); err == nil {
			t.Errorf("reviews %s read as %s, want an error", reply, view)
		}
	}
	out, err := flakeChecksJSON(7, "o/r")
	if err != nil {
		t.Fatal(err)
	}
	failing, err := parseFailingChecks(out)
	if err != nil || len(failing) != 1 || failing[0].RunID != "42" {
		t.Fatalf("failing = %+v, err = %v, want the run to rerun", failing, err)
	}
	const rerun = "api -X POST repos/o/r/actions/runs/42/rerun-failed-jobs"
	replies[rerun] = ""
	log := cloudGH(t, replies)
	if err := RerunFailed("42", "o/r"); err != nil {
		t.Fatal(err)
	}
	if calls, err := os.ReadFile(log); err != nil || string(calls) != rerun+"\n" {
		t.Fatalf("calls = %q, err = %v, want only %q", calls, err, rerun)
	}
	delete(replies, rerun)
	cloudGH(t, replies)
	if err := RerunFailed("42", "o/r"); err == nil || !strings.Contains(err.Error(), "run 42 with `gh "+rerun+"`") {
		t.Fatalf("refused rerun: err = %v, want the run and the call that failed", err)
	}
}
