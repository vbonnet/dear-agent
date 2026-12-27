package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

func TestNewPRIndex_PicksThePullRequestThatSpeaksForTheBranch(t *testing.T) {
	idx := newPRIndex([]prListEntry{
		{Number: 9, State: "CLOSED", HeadRefName: "retried", HeadRefOid: "c9"},
		{Number: 4, State: "MERGED", HeadRefName: "retried", HeadRefOid: "c4"},
		{Number: 8, State: "MERGED", HeadRefName: "reopened", HeadRefOid: "c8"},
		{Number: 3, State: "OPEN", HeadRefName: "reopened", HeadRefOid: "c3"},
		{Number: 7, State: "MERGED", HeadRefName: "someone-elses", HeadRefOid: "c7", IsCrossRepository: true},
	}, 10)

	tests := []struct {
		branch string
		want   PullRequestHead
		found  bool
	}{
		{"retried", PullRequestHead{Number: 9, State: "CLOSED", HeadOID: "c9"}, true},
		{"reopened", PullRequestHead{Number: 3, State: "OPEN", HeadOID: "c3"}, true},
		{"someone-elses", PullRequestHead{}, false},
		{"never-opened", PullRequestHead{}, false},
	}
	for _, tc := range tests {
		if got, found := idx.Lookup(tc.branch); got != tc.want || found != tc.found {
			t.Errorf("Lookup(%s) = %+v, %v; want %+v, %v", tc.branch, got, found, tc.want, tc.found)
		}
	}
	if !idx.Complete {
		t.Error("a listing below its limit is complete")
	}
	if cut := newPRIndex(make([]prListEntry, 10), 10); cut.Complete {
		t.Error("a listing at its limit may have been cut and is not complete")
	}
}

// A merged pull request is a reason to remove the branch's worktree, so gh's
// answer counts only when it is about this very branch.
func TestPullRequestForBranch(t *testing.T) {
	const merged = `{"number":5,"state":"MERGED","headRefName":"feature","headRefOid":"c5","isCrossRepository":false}`
	repo := filepath.Join(t.TempDir(), "repo")
	initTestRepo(t, repo)

	tests := []struct {
		name, repo, branch, stub string
		want                     PullRequestHead
		known                    bool
	}{
		{"this branch", repo, "feature", "printf '%s' '" + merged + "'",
			PullRequestHead{Number: 5, State: "MERGED", HeadOID: "c5"}, true},
		// gh reads a branch called 5 as pull request number 5.
		{"another branch's pull request", repo, "5", "printf '%s' '" + merged + "'", PullRequestHead{}, false},
		{"a fork's branch of the same name", repo, "feature",
			"printf '%s' '" + strings.Replace(merged, "false", "true", 1) + "'", PullRequestHead{}, false},
		{"no pull request", repo, "feature", "echo 'no pull requests found' >&2; exit 1", PullRequestHead{}, false},
		{"an answer that is not JSON", repo, "feature", "echo 'a new release of gh is available'", PullRequestHead{}, false},
		{"no branch", repo, "", "printf '%s' '" + merged + "'", PullRequestHead{}, false},
		{"no repository", t.TempDir(), "feature", "printf '%s' '" + merged + "'", PullRequestHead{}, false},
		{"a branch that looks like an option", repo, "--web",
			`case "$*" in *"-- --web") printf '%s' '` + strings.Replace(merged, "feature", "--web", 1) + "';; *) exit 1;; esac",
			PullRequestHead{Number: 5, State: "MERGED", HeadOID: "c5"}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\n"+tc.stub+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			got, known := PullRequestForBranch(tc.repo, tc.branch)
			if got != tc.want || known != tc.known {
				t.Errorf("got %+v, %v; want %+v, %v", got, known, tc.want, tc.known)
			}
		})
	}
}

func TestHasCommitsBeyondPR(t *testing.T) {
	dir := t.TempDir()
	repo, remote := filepath.Join(dir, "repo"), filepath.Join(dir, "remote.git")
	initTestRepo(t, repo)
	git := func(where string, args ...string) string {
		t.Helper()
		out, err := gittest.Command(t, where, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(dir, "init", "--bare", remote)
	git(repo, "remote", "add", "origin", remote)
	git(repo, "checkout", "-b", "feature")
	commitFile(t, repo, "a.txt", "1", "the work")
	tip := git(repo, "rev-parse", "HEAD")

	// GitHub's "update branch" adds a commit on top that this clone never saw.
	other := filepath.Join(dir, "elsewhere")
	git(repo, "push", "origin", "feature")
	git(dir, "clone", "--branch", "feature", remote, other)
	git(other, "config", "user.email", "t@example.com")
	git(other, "config", "user.name", "t")
	commitFile(t, other, "b.txt", "1", "update from base")
	updated := git(other, "rev-parse", "HEAD")
	git(other, "push", "origin", "HEAD:refs/pull/7/head")

	check := func(name string, pr PullRequestHead, want bool, wantErr bool) {
		t.Helper()
		got, err := HasCommitsBeyondPR(repo, "feature", pr)
		if got != want || (err != nil) != wantErr {
			t.Errorf("%s: got %v, %v; want %v, error=%v", name, got, err, want, wantErr)
		}
	}
	check("merged exactly this commit", PullRequestHead{Number: 7, HeadOID: tip}, false, false)
	check("merged after an update on GitHub", PullRequestHead{Number: 7, HeadOID: updated}, false, false)
	check("head cannot be found anywhere",
		PullRequestHead{Number: 8, HeadOID: strings.Repeat("a", 40)}, true, true)
	check("head unknown", PullRequestHead{Number: 7}, true, true)

	commitFile(t, repo, "c.txt", "1", "more work after the merge")
	check("branch went on after the merge", PullRequestHead{Number: 7, HeadOID: updated}, true, false)
	check("branch went on from the merged commit", PullRequestHead{Number: 7, HeadOID: tip}, true, false)
}
