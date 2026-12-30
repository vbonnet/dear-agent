package safegit

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	lowerHead     = "3333333333333333333333333333333333333333"
	callStack     = "api repos/o/r/stacks/43"
	callLowerPull = "api repos/o/r/pulls/6"
	callLowerCmp  = "api repos/o/r/compare/" + cloudBase + "..." + lowerHead
	stackField    = `"stack":{"id":9,"number":43,"position":2,"size":2},`
)

// stackReplies is PR 7 on top of PR 6 on main, where both pass every gate.
func stackReplies() map[string]string {
	replies := maps.Clone(cloudReplies())
	for call, reply := range cloudReplies() {
		lower := strings.NewReplacer("pulls/7", "pulls/6", `"number":7`, `"number":6`, "pull/7", "pull/6",
			cloudHead, lowerHead, "no-such-local-branch", "lower")
		replies[lower.Replace(call)] = lower.Replace(reply)
	}
	replies[callPull] = strings.NewReplacer(`"number":7,`, `"number":7,`+stackField, `"base":{"ref":"main"}`, `"base":{"ref":"lower"}`).Replace(replies[callPull])
	replies["api --paginate --slurp repos/o/r/rules/branches/lower?per_page=100"] = `[[]]`
	replies["api repos/o/r/branches/lower"] = `{"name":"lower","protected":false,"protection":{"enabled":false}}`
	replies["api repos/o/r/git/ref/heads%2Flower"] = `{"ref":"refs/heads/lower","object":{"sha":"` + lowerHead + `","type":"commit"}}`
	replies["api repos/o/r/compare/"+lowerHead+"..."+cloudHead] = `{"status":"ahead","base_commit":{"sha":"` + lowerHead + `"},"merge_base_commit":{"sha":"` + lowerHead + `"}}`
	replies[callStack] = `{"number":43,"open":true,"pull_requests":[
		{"number":5,"state":"closed","merged_at":"2026-01-01T00:00:00Z","head":{"sha":"4"}},
		{"number":6,"state":"open","merged_at":null,"head":{"sha":"` + lowerHead + `"}},
		{"number":7,"state":"open","merged_at":null,"head":{"sha":"` + cloudHead + `"}},
		{"number":8,"state":"open","merged_at":null,"head":{"sha":"5"}}]}`
	return replies
}

// SAFEGIT-54, SAFEGIT-55: GitHub merges every open pull request below a stacked
// one with it, so each must pass by itself and the caller must have asked.
func TestStackMergeGatesEveryPullRequestItLands(t *testing.T) {
	set := func(call, reply string) func(map[string]string) {
		return func(r map[string]string) { r[call] = reply }
	}
	edit := func(call, from, to string) func(map[string]string) {
		return func(r map[string]string) {
			if !strings.Contains(r[call], from) {
				panic("no " + from + " in the reply to " + call)
			}
			r[call] = strings.Replace(r[call], from, to, 1)
		}
	}
	for _, tc := range []struct {
		name    string
		noStack bool
		change  func(map[string]string)
		want    string // empty when every gate passes
	}{
		{name: "both pass"},
		{name: "not asked for", noStack: true, want: "GitHub would also merge #6 from below PR #7"},
		{name: "nothing open below", noStack: true, change: edit(callStack, `{"number":6,"state":"open","merged_at":null`, `{"number":6,"state":"closed","merged_at":"2026-01-01T00:00:00Z"`)},
		{name: "a draft below", change: edit(callLowerPull, `"draft":false`, `"draft":true`), want: "PR #6 below it: state gate"},
		{name: "a failed check below", change: edit("api --paginate --slurp repos/o/r/commits/"+lowerHead+"/check-runs?filter=latest&per_page=100", `"success"`, `"failure"`), want: "PR #6 below it: CI gate"},
		{name: "an open thread below", change: edit("api repos/o/r/pulls/6/ccr/review_threads", `"resolved":true`, `"resolved":false`), want: "PR #6 below it: review-thread gate"},
		{name: "a fresh commit below", change: edit("api --paginate --slurp repos/o/r/pulls/6/commits?per_page=100", "2026-01-01T00:00:00Z", time.Now().UTC().Format(time.RFC3339)), want: "PR #6 below it: soak gate"},
		{name: "the stack is behind main", change: set(callLowerCmp, `{"status":"diverged","base_commit":{"sha":"`+cloudBase+`"},"merge_base_commit":{"sha":"`+lowerHead+`"}}`), want: "PR #6 below it doesn't contain its base"},
		{name: "a new head below", change: edit(callStack, lowerHead, "6666"), want: "PR #6 moved from head 6666"},
		{name: "a new head on top", change: edit(callStack, cloudHead, "6666"), want: "not the gated"},
		{name: "closed below", change: edit(callStack, `{"number":6,"state":"open"`, `{"number":6,"state":"closed"`), want: "PR #6 below it is closed without being merged"},
		{name: "another stack", change: edit(callStack, `"number":43`, `"number":44`), want: "the reply is for stack 44"},
		{name: "not in its stack", change: edit(callStack, `"number":7`, `"number":70`), want: "PR #7 is not in it"},
		{name: "an entry without a head", change: edit(callStack, lowerHead, ""), want: "an entry has no number or head"},
		{name: "no answer", change: func(r map[string]string) { delete(r, callStack) }, want: "reading stack 43"},
		{name: "broken answer", change: set(callStack, `[`), want: "parsing stack 43"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
			replies := stackReplies()
			if tc.change != nil {
				tc.change(replies)
			}
			log := cloudGH(t, replies)
			err := SafeMergeContext(context.Background(), MergeConfig{PRNumber: 7, Repo: "o/r", DryRun: true, Stack: !tc.noStack})
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("blocked: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("got %v, want an error with %q", err, tc.want)
			}
			calls, readErr := os.ReadFile(log)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if strings.Contains(string(calls), "-X PUT") {
				t.Errorf("a gate check changed something on GitHub:\n%s", calls)
			}
		})
	}
}

// SAFEGIT-54: a refused stack must not reach GitHub, and an accepted one is a
// single request for the top pull request.
func TestStackMergeSendsOneRequest(t *testing.T) {
	const callAsync = "api -X PUT repos/o/r/pulls/7/merge-async -f merge_method=squash -f sha=" + cloudHead
	for _, tc := range []struct{ stack, behind bool }{{}, {stack: true}, {stack: true, behind: true}} {
		stack := tc.stack && !tc.behind
		t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
		replies := stackReplies()
		replies[callAsync] = `{}`
		if tc.behind { // Must be reported and not answered with a branch update.
			replies["api repos/o/r/compare/"+lowerHead+"..."+cloudHead] = `{"status":"diverged","base_commit":{"sha":"` + lowerHead + `"},"merge_base_commit":{"sha":"` + cloudBase + `"}}`
		}
		log := cloudGH(t, replies)
		err := SafeMergeContext(context.Background(), MergeConfig{
			PRNumber: 7, Repo: "o/r", Stack: tc.stack,
			WatchTimeout: 50 * time.Millisecond, WatchInterval: 5 * time.Millisecond,
		})
		calls, readErr := os.ReadFile(log)
		if readErr != nil {
			t.Fatal(readErr)
		}
		want := 0
		if stack {
			want = 1 // The fake PR stays open, so the merge then reads as pending.
		}
		if got := strings.Count(string(calls), callAsync); got != want || strings.Count(string(calls), "-X PUT") != want {
			t.Errorf("%+v sent %d merge requests, want %d (%v):\n%s", tc, got, want, err, calls)
		}
		if err == nil {
			t.Errorf("%+v: want an error, because the fake pull request never merges", tc)
		}
	}
}

// SAFEGIT-55: a completed stack merge leaves an audit entry for each pull
// request that it landed, and its last read compares the stack with main.
func TestStackMergeAuditsEachPullRequest(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("SAFE_MERGE_AUDIT_DIR", dir)
	replies := stackReplies()
	const callAsync = "api -X PUT repos/o/r/pulls/7/merge-async -f merge_method=squash -f sha=" + cloudHead
	replies[callAsync] = `{}`
	log := cloudGH(t, replies)

	// Once the merge was asked for, the pull request reads as merged.
	gh := filepath.Join(filepath.Dir(log), "gh")
	script, err := os.ReadFile(gh)
	if err != nil {
		t.Fatal(err)
	}
	merged := fmt.Sprintf("#!/bin/sh\nif [ \"$*\" = %q ] && grep -q merge-async '%s'; then echo '%s'; exit; fi\n",
		callPull, log, cloudPull("closed", "unknown", true))
	if err := os.WriteFile(gh, []byte(merged+string(script)), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := SafeMergeContext(context.Background(), MergeConfig{PRNumber: 7, Repo: "o/r", Stack: true}); err != nil {
		t.Fatal(err)
	}
	audit, err := os.ReadFile(filepath.Join(dir, "safe-merge-audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var landed []int
	for line := range strings.Lines(string(audit)) {
		var entry AuditEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		if entry.Event == "merged" {
			landed = append(landed, entry.PR)
		}
	}
	if !slices.Equal(landed, []int{7, 6}) {
		t.Errorf("the audit log says that %v merged, want 7 and 6:\n%s", landed, audit)
	}

	calls, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	before, _, _ := strings.Cut(string(calls), callAsync)
	reads := strings.Split(strings.TrimSpace(before), "\n")
	last := slices.Index(reads, callLowerCmp)
	if last < 0 || last < slices.Index(reads, "api repos/o/r/compare/"+lowerHead+"..."+cloudHead) {
		t.Errorf("PR 6 must be compared with main after PR 7 with its branch:\n%s", before)
	}
	for _, read := range reads[max(last, 0)+1:] {
		if read != callLowerPull && read != callBaseRef {
			t.Errorf("%q comes between the comparison with main and the merge", read)
		}
	}
}

// SAFEGIT-55: one pull request must not use up another's flaky-check retries.
func TestStackMergeCountsFlakyRetriesPerPullRequest(t *testing.T) {
	top := MergeConfig{PRNumber: 7, flakeState: map[int]map[string]int{}}
	lower := top
	lower.PRNumber = 6
	top.flakeRetries()["Build"]++
	if got := lower.flakeRetries()["Build"]; got != 0 {
		t.Errorf("PR 6 starts with %d retries spent, want 0", got)
	}
	again := top // Each watch attempt gets a copy.
	if got := again.flakeRetries()["Build"]; got != 1 {
		t.Errorf("PR 7 has %d retries spent on its next attempt, want 1", got)
	}
}

// SAFEGIT-56: a branch update adds a merge commit, and a stack has to stay linear. That
// holds for the lowest pull request too, which has nothing below it.
func TestStackMergeNeverUpdatesABranch(t *testing.T) {
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	replies := cloudReplies()
	replies[callPull] = strings.Replace(cloudPull("open", "behind", false), `"number":7,`, `"number":7,`+stackField, 1)
	replies[callStack] = `{"number":43,"pull_requests":[
		{"number":7,"state":"open","head":{"sha":"` + cloudHead + `"}},
		{"number":8,"state":"open","head":{"sha":"5"}}]}`
	replies[callCompare] = `{"status":"diverged","base_commit":{"sha":"` + cloudBase + `"},"merge_base_commit":{"sha":"` + lowerHead + `"}}`
	log := cloudGH(t, replies)
	err := SafeMergeContext(context.Background(), MergeConfig{PRNumber: 7, Repo: "o/r"})
	if err == nil || !strings.Contains(err.Error(), "rebase the stack") {
		t.Errorf("got %v, want the way to rebase a stack", err)
	}
	calls, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if strings.Contains(string(calls), "-X PUT") {
		t.Errorf("a stacked branch was updated:\n%s", calls)
	}
}
