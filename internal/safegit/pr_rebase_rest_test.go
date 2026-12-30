package safegit

import (
	"context"
	"strings"
	"testing"
)

const callUpdate = "api -X PUT repos/o/r/pulls/7/update-branch -f expected_head_sha=" + cloudHead

func cloudRebaseReplies(contains bool) map[string]string {
	compare := `{"status":"diverged","base_commit":{"sha":"` + cloudBase + `"},"merge_base_commit":{"sha":"` + strings.Repeat("3", 40) + `"}}`
	if contains {
		compare = `{"status":"ahead","base_commit":{"sha":"` + cloudBase + `"},"merge_base_commit":{"sha":"` + cloudBase + `"}}`
	}
	return map[string]string{
		callPull: `{"node_id":"PR_x","state":"open","head":{"ref":"fix/thing","sha":"` + cloudHead + `","repo":{"full_name":"o/r"}},
			"base":{"ref":"main","repo":{"default_branch":"main"}}}`,
		callBaseRef: `{"ref":"refs/heads/main","object":{"sha":"` + cloudBase + `","type":"commit"}}`,
		callCompare: compare,
		callUpdate:  `{"message":"Updating pull request branch."}`,
	}
}

func cloudRebase(t *testing.T, dryRun bool, replies map[string]string) (*PRRebaseResult, string, error) {
	t.Helper()
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	log := cloudGH(t, replies)
	res, err := SafeRebasePR(context.Background(), PRRebaseConfig{Repo: "o/r", PR: 7, DryRun: dryRun}, nil)
	return res, readFreshnessCalls(t, log), err
}

// SAFE-REBASE-09: a cloud session merges the base in, pinned to the head that
// was read, and never asks for GraphQL.
func TestCloudSafeRebasePR(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		contains, dryRun         bool
		wantUpdated, wantCurrent bool
	}{
		{name: "behind", wantUpdated: true},
		{name: "behind, dry run", dryRun: true},
		{name: "current", contains: true, wantCurrent: true},
		{name: "current, dry run", contains: true, dryRun: true, wantCurrent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, calls, err := cloudRebase(t, tc.dryRun, cloudRebaseReplies(tc.contains))
			if err != nil {
				t.Fatal(err)
			}
			if res.Updated != tc.wantUpdated || res.AlreadyCurrent != tc.wantCurrent || res.HeadSHA != cloudHead {
				t.Errorf("result = %+v", res)
			}
			if got := strings.Contains(calls, callUpdate); got != tc.wantUpdated {
				t.Errorf("update requested = %t, want %t: %s", got, tc.wantUpdated, calls)
			}
			if strings.Contains(calls, "graphql") {
				t.Errorf("GraphQL was asked: %s", calls)
			}
		})
	}
}

// Every guard of the rebase holds here too, and an answer that proves nothing
// stops the update.
func TestCloudSafeRebasePRRefuses(t *testing.T) {
	replace := func(call, old, new string) func(map[string]string) {
		return func(r map[string]string) {
			if !strings.Contains(r[call], old) {
				panic(old + " is not in " + r[call])
			}
			r[call] = strings.Replace(r[call], old, new, 1)
		}
	}
	for name, change := range map[string]func(map[string]string){
		"closed":             replace(callPull, `"open"`, `"closed"`),
		"fork":               replace(callPull, `"o/r"`, `"x/r"`),
		"protected head":     replace(callPull, `"fix/thing"`, `"master"`),
		"head is no commit":  replace(callPull, cloudHead, "abc"),
		"base unreadable":    func(r map[string]string) { delete(r, callBaseRef) },
		"another base":       replace(callBaseRef, "refs/heads/main", "refs/heads/next"),
		"compare unreadable": func(r map[string]string) { delete(r, callCompare) },
		"compare incomplete": replace(callCompare, `"status":"diverged",`, ``),
		"compare of another": replace(callCompare, cloudBase, strings.Repeat("4", 40)),
		"unknown comparison": replace(callCompare, "diverged", "new-state"),
		"GitHub refuses it":  func(r map[string]string) { delete(r, callUpdate) },
	} {
		t.Run(name, func(t *testing.T) {
			replies := cloudRebaseReplies(false)
			change(replies)
			res, calls, err := cloudRebase(t, false, replies)
			if err == nil {
				t.Fatalf("want a refusal, got %+v", res)
			}
			if name == "head is no commit" && (!strings.Contains(err.Error(), "not a commit ID") || strings.Contains(calls, "compare/")) {
				t.Errorf("err = %v after %s, want the head refused before it is compared", err, calls)
			}
			if res.Updated || res.AlreadyCurrent {
				t.Errorf("result = %+v", res)
			}
			if name != "GitHub refuses it" && strings.Contains(calls, "update-branch") {
				t.Errorf("an update was requested: %s", calls)
			}
		})
	}
}
