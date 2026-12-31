package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/mergeloop"
	"github.com/vbonnet/dear-agent/internal/safegit"
)

const cloudHead = "1111111111111111111111111111111111111111"

// installCloudGH puts a gh on PATH that answers the calls in replies and
// refuses every other one, as a cloud session refuses `gh pr` and GraphQL. It
// returns a reader of the calls made.
func installCloudGH(t *testing.T, replies map[string]string) func() string {
	t.Helper()
	dir := t.TempDir()
	var body strings.Builder
	fmt.Fprintf(&body, "printf '%%s\\n' \"$*\" >> '%s/log'\ncase \"$*\" in\n", dir)
	i := 0
	for call, reply := range replies {
		file := fmt.Sprintf("%s/reply-%d", dir, i)
		if err := os.WriteFile(file, []byte(reply), 0o600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&body, "  %q) cat '%s' ;;\n", call, file)
		i++
	}
	body.WriteString("  *) echo \"HTTP 403: refused: $*\" >&2; exit 1 ;;\nesac\n")
	installMergeLoopFakeGH(t, body.String())
	t.Setenv("CLAUDE_CODE_REMOTE", "true")
	return func() string {
		calls, err := os.ReadFile(dir + "/log")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return string(calls)
	}
}

const callCloudList = "api --paginate --slurp repos/owner/repo/pulls?state=open&sort=created&direction=desc&per_page=100"

func callCloudPull(number int) string { return fmt.Sprintf("api repos/owner/repo/pulls/%d", number) }
func callCloudFiles(number int) string {
	return fmt.Sprintf("api --paginate --slurp repos/owner/repo/pulls/%d/files?per_page=100", number)
}
func callCloudReviews(number int) string {
	return fmt.Sprintf("api --paginate --slurp repos/owner/repo/pulls/%d/reviews?per_page=100", number)
}

// cloudPullJSON serves both as an entry of the list and as the reply about one
// pull request, which has the same fields and more.
func cloudPullJSON(number int, login, kind string) string {
	return fmt.Sprintf(`{"number":%d,"title":"T","state":"open","draft":false,"mergeable":true,"mergeable_state":"clean",
		"labels":[],"user":{"login":%q,"type":%q},"base":{"ref":"main","repo":{"full_name":"owner/repo"}},
		"head":{"ref":"feature","sha":%q,"repo":{"full_name":"owner/repo","name":"repo","owner":{"login":"owner"}}}}`,
		number, login, kind, cloudHead)
}

func cloudListReplies(pulls map[int]string) map[string]string {
	var list []string
	replies := map[string]string{}
	for number := 50; number > 0; number-- {
		pull, ok := pulls[number]
		if !ok {
			continue
		}
		list = append(list, pull)
		replies[callCloudPull(number)] = pull
		replies[callCloudFiles(number)] = `[[{"filename":"README.md"}]]`
		replies[callCloudReviews(number)] = `[[]]`
	}
	replies[callCloudList] = "[[" + strings.Join(list, ",") + "]]"
	return replies
}

func passingLister() *ghLister {
	return &ghLister{project: func(context.Context, int, string) ([]safegit.RequiredCheck, error) {
		return []safegit.RequiredCheck{{Name: "Build", Status: safegit.RequiredCheckPassing}}, nil
	}}
}

// MLC-24: over REST each fact about a pull request classifies it as it does
// elsewhere, and a missing one never lets it reach green.
func TestCloudListClassifies(t *testing.T) {
	const reviewed = `{"user":{"login":%q},"state":%q,"submitted_at":"2026-01-01T00:00:00Z"}`
	review := func(login, state string) string { return fmt.Sprintf(reviewed, login, state) }
	reviews := func(all ...string) func(map[string]string) {
		return func(r map[string]string) { r[callCloudReviews(42)] = "[[" + strings.Join(all, ",") + "]]" }
	}
	pull := func(old, new string) func(map[string]string) {
		return func(r map[string]string) {
			if !strings.Contains(r[callCloudPull(42)], old) {
				panic(old + " is not in the pull request")
			}
			r[callCloudPull(42)] = strings.Replace(r[callCloudPull(42)], old, new, 1)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(map[string]string)
		want   mergeloop.State
	}{
		{"green", func(map[string]string) {}, mergeloop.StateGreen},
		{"advisory check failing", pull(`"clean"`, `"unstable"`), mergeloop.StateGreen},
		{"behind", pull(`"clean"`, `"behind"`), mergeloop.StateBehind},
		{"conflicts", pull(`"mergeable":true`, `"mergeable":false`), mergeloop.StateConflicted},
		{"mergeability unknown", pull(`"mergeable":true`, `"mergeable":null`), mergeloop.StateCIPending},
		{"draft since the list", pull(`"draft":false`, `"draft":true`), mergeloop.StateDraft},
		{"held by a label", pull(`"labels":[]`, `"labels":[{"name":"needs-human"}]`), mergeloop.StateBlockedPolicy},
		{"sensitive path", func(r map[string]string) { r[callCloudFiles(42)] = `[[{"filename":"AGENTS.md"}]]` }, mergeloop.StateBlockedPolicy},

		{"changes requested", reviews(review("a", "CHANGES_REQUESTED")), mergeloop.StateBlockedPolicy},
		{"changes requested, then a comment", reviews(review("a", "CHANGES_REQUESTED"), review("a", "COMMENTED")), mergeloop.StateBlockedPolicy},
		{"changes requested, then another approves", reviews(review("a", "CHANGES_REQUESTED"), review("b", "APPROVED")), mergeloop.StateBlockedPolicy},
		{"changes requested, then approved", reviews(review("a", "CHANGES_REQUESTED"), review("a", "APPROVED")), mergeloop.StateGreen},
		{"approved, then changes requested", reviews(review("a", "APPROVED"), review("a", "CHANGES_REQUESTED")), mergeloop.StateBlockedPolicy},
		{"request dismissed", reviews(review("a", "DISMISSED")), mergeloop.StateGreen},
		{"one of two requests dismissed", reviews(review("a", "CHANGES_REQUESTED"), review("a", "DISMISSED")), mergeloop.StateBlockedPolicy},
		{"deleted accounts disagree", reviews(review("ghost", "CHANGES_REQUESTED"), review("ghost", "APPROVED")), mergeloop.StateBlockedPolicy},

		{"pull request unreadable", func(r map[string]string) { delete(r, callCloudPull(42)) }, mergeloop.StateCIPending},
		{"labels missing", pull(`"labels":[],`, ``), mergeloop.StateCIPending},
		{"reviews unreadable", func(r map[string]string) { delete(r, callCloudReviews(42)) }, mergeloop.StateCIPending},
		{"reviews missing", func(r map[string]string) { r[callCloudReviews(42)] = `[]` }, mergeloop.StateCIPending},
		{"files missing", func(r map[string]string) { r[callCloudFiles(42)] = `[]` }, mergeloop.StateCIPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replies := cloudListReplies(map[int]string{42: cloudPullJSON(42, "Owner", "User")})
			tc.change(replies)
			calls := installCloudGH(t, replies)
			prs, err := passingLister().ListOpen(context.Background(), "owner/repo", 50)
			if err != nil || len(prs) != 1 {
				t.Fatalf("ListOpen() = %+v, %v, want one pull request", prs, err)
			}
			if got := mergeloop.NewPolicy().Classify(prs[0], 0, false); got.State != tc.want {
				t.Errorf("state = %s (%s), want %s", got.State, got.Reason, tc.want)
			}
			if prs[0].HeadSHA != cloudHead || prs[0].HeadRefName != "feature" {
				t.Errorf("head = %s %s", prs[0].HeadRefName, prs[0].HeadSHA)
			}
			if log := calls(); strings.Contains(log, "graphql") || strings.Contains(log, "pr list") {
				t.Errorf("a refused route was asked: %s", log)
			}
		})
	}
}

// MLC-15 and MLC-12: only trusted pull requests are read, and one that cannot
// be read holds up no other.
func TestCloudListKeepsToTrustedPRs(t *testing.T) {
	fork := strings.Replace(cloudPullJSON(41, "owner", "User"), `"sha":"`+cloudHead+`","repo":{"full_name":"owner/repo"`,
		`"sha":"`+cloudHead+`","repo":{"full_name":"x/repo"`, 1)
	replies := cloudListReplies(map[int]string{
		45: cloudPullJSON(45, "owner", "User"),
		44: cloudPullJSON(44, "dependabot[bot]", "Bot"),
		43: cloudPullJSON(43, "dependabot", "User"),
		42: cloudPullJSON(42, "stranger", "User"),
		41: fork,
		40: cloudPullJSON(40, "owner", "User"),
	})
	delete(replies, callCloudPull(45))
	replies[callCloudPull(40)] = strings.Replace(replies[callCloudPull(40)], `"open"`, `"closed"`, 1)
	calls := installCloudGH(t, replies)
	prs, err := passingLister().ListOpen(context.Background(), "owner/repo", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(prs) != 2 || prs[0].Number != 45 || prs[1].Number != 44 {
		t.Fatalf("kept %+v, want 45 and 44", prs)
	}
	policy := mergeloop.NewPolicy()
	if a, b := policy.Classify(prs[0], 0, false), policy.Classify(prs[1], 0, false); a.State != mergeloop.StateCIPending || b.State != mergeloop.StateGreen {
		t.Errorf("unreadable = %s, next = %s, want pending and green", a.State, b.State)
	}
	for _, number := range []int{41, 42, 43} {
		if strings.Contains(calls(), callCloudPull(number)+"\n") {
			t.Errorf("PR #%d is not trusted but was read", number)
		}
	}
}

// MLC-15: a pull request stacked on another one waits here too, by the target
// it has when it is read and not when it was listed.
func TestCloudListLeavesStackedPRs(t *testing.T) {
	const onMain, stacked = `"base":{"ref":"main"`, `"base":{"ref":"parent"`
	replies := cloudListReplies(map[int]string{
		43: strings.Replace(cloudPullJSON(43, "owner", "User"), onMain, stacked, 1),
		42: cloudPullJSON(42, "owner", "User"),
		41: cloudPullJSON(41, "owner", "User"),
	})
	replies[callCloudPull(41)] = strings.Replace(replies[callCloudPull(41)], onMain, stacked, 1)
	installCloudGH(t, replies)
	prs, err := passingLister().ListOpen(context.Background(), "owner/repo", 50)
	if err != nil || len(prs) != 1 || prs[0].Number != 42 || prs[0].BaseRefName != "main" {
		t.Errorf("ListOpen() = %+v, %v, want only #42, on main", prs, err)
	}
}

// Most open pull requests can be drafts, so each read saved shortens a pass.
func TestCloudListDoesNotReadDrafts(t *testing.T) {
	draft := strings.Replace(cloudPullJSON(42, "owner", "User"), `"draft":false`, `"draft":true`, 1)
	calls := installCloudGH(t, cloudListReplies(map[int]string{42: draft}))
	prs, err := passingLister().ListOpen(context.Background(), "owner/repo", 50)
	if err != nil || len(prs) != 1 {
		t.Fatalf("ListOpen() = %+v, %v, want the draft", prs, err)
	}
	if got := mergeloop.NewPolicy().Classify(prs[0], 0, false).State; got != mergeloop.StateDraft {
		t.Errorf("state = %s, want %s", got, mergeloop.StateDraft)
	}
	// Without a projection error the driver would reset the repair attempts.
	if prs[0].CheckProjectionError == "" {
		t.Error("the unread checks of a draft read as passing")
	}
	if got := calls(); got != callCloudList+"\n" {
		t.Errorf("calls = %s, want only the list", got)
	}
}

// MLC-13: above the cap every open pull request counts and none is read.
func TestCloudListOverCap(t *testing.T) {
	calls := installCloudGH(t, cloudListReplies(map[int]string{
		42: cloudPullJSON(42, "owner", "User"), 41: cloudPullJSON(41, "stranger", "User"),
	}))
	prs, err := passingLister().ListOpen(context.Background(), "owner/repo", 1)
	if err != nil || len(prs) != 2 {
		t.Fatalf("ListOpen() = %+v, %v, want both", prs, err)
	}
	if got := calls(); got != callCloudList+"\n" {
		t.Errorf("calls = %s, want only the list", got)
	}
}

func TestCloudListFailures(t *testing.T) {
	installCloudGH(t, nil)
	if prs, err := passingLister().ListOpen(context.Background(), "owner/repo", 50); err == nil {
		t.Errorf("a refused list read as %d open pull requests", len(prs))
	}
	installCloudGH(t, cloudListReplies(map[int]string{42: cloudPullJSON(42, "owner", "User")}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := passingLister().ListOpen(ctx, "owner/repo", 50); err == nil {
		t.Error("a canceled list must be an error")
	}
}
