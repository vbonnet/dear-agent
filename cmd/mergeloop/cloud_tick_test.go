package main

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"testing"
)

// One whole dry-run pass in a cloud session: a green pull request goes through
// every gate of safe-merge, one that is behind goes to the rebaser, and GitHub is
// asked to change nothing. The update itself is safegit's TestCloudSafeRebasePR.
func TestCloudTick(t *testing.T) {
	const base = "2222222222222222222222222222222222222222"
	head := "repos/owner/repo/commits/" + cloudHead
	behind := strings.Replace(cloudPullJSON(41, "dependabot[bot]", "Bot"), `"clean"`, `"behind"`, 1)
	replies := cloudListReplies(map[int]string{42: cloudPullJSON(42, "owner", "User"), 41: behind})
	maps.Copy(replies, map[string]string{
		"api repos/owner/repo/issues?state=open&per_page=1&labels=mergeloop-paused": `[]`,
		"api repos/owner/repo": `{"default_branch":"main"}`,
		"api -X GET repos/owner/repo/actions/runs -f branch=main -f event=push -f per_page=100": `{"workflow_runs":[
			{"id":1,"name":"CI","event":"push","workflow_id":9,"run_number":1,"run_attempt":1,"head_sha":"` + base + `","status":"completed","conclusion":"success"}]}`,
		"api --paginate --slurp " + head + "/check-runs?filter=latest&per_page=100": `[{"total_count":1,"check_runs":[
			{"name":"Build","status":"completed","conclusion":"success","app":{"id":15368},"check_suite":{"id":1}}]}]`,
		"api --paginate --slurp " + head + "/status?per_page=100": `[{"total_count":0,"statuses":[]}]`,
		"api --paginate --slurp repos/owner/repo/actions/runs?head_sha=" + cloudHead + "&per_page=100": `[{"total_count":1,"workflow_runs":[
			{"workflow_id":9,"run_number":1,"event":"pull_request","check_suite_id":1}]}]`,
		"api --paginate --slurp repos/owner/repo/rules/branches/main?per_page=100": `[[{"type":"required_status_checks",
			"parameters":{"required_status_checks":[{"context":"Build","integration_id":15368}]}}]]`,
		"api repos/owner/repo/branches/main": `{"name":"main","protection":{"enabled":false}}`,
		"api --paginate --slurp repos/owner/repo/pulls/42/commits?per_page=100": `[[{"sha":"` + cloudHead + `",
			"commit":{"committer":{"date":"2026-01-01T00:00:00Z"}}}]]`,
		callCloudThreads:  `[]`,
		callCloudComments: `[[]]`,
		"api repos/owner/repo/git/ref/heads%2Fmain": `{"ref":"refs/heads/main","object":{"sha":"` + base + `","type":"commit"}}`,
		"api repos/owner/repo/compare/" + base + "..." + cloudHead: `{"status":"ahead","base_commit":{"sha":"` + base + `"},
			"merge_base_commit":{"sha":"` + base + `"}}`,
	})
	dir := t.TempDir()
	for _, name := range []string{"DEAR_AGENT_STATE_DIR", "MERGELOOP_AUDIT_DIR", "SAFE_MERGE_AUDIT_DIR"} {
		t.Setenv(name, dir)
	}
	t.Chdir(dir) // away from this repository's own safe-merge settings
	calls := installCloudGH(t, replies)

	var opts options
	if err := newMergeLoopFlagSet("tick", &opts).Parse([]string{"--dry-run", "--pause-variable="}); err != nil {
		t.Fatal(err)
	}
	driver, err := newDriver("owner/repo", opts)
	if err != nil {
		t.Fatal(err)
	}
	res, err := driver.Tick(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("open=%d merged=%d rebased=%d escalated=%d", res.OpenPRs, res.Merged, res.Rebased, res.Escalated); got != "open=2 merged=1 rebased=1 escalated=0" {
		t.Errorf("%s, want the green one merged and the other rebased; calls:\n%s", got, calls())
	}
	for _, refused := range []string{"-X P", "-X DELETE", "graphql", "pr list", "pr view", "actions/variables"} {
		if strings.Contains(calls(), refused) {
			t.Errorf("a dry run in a cloud session asked for %q:\n%s", refused, calls())
		}
	}
	if !strings.Contains(calls(), "compare/"+base) {
		t.Error("the merge gates did not run to the last one")
	}
}
