package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	head    = "1111111111111111111111111111111111111111"
	base    = "2222222222222222222222222222222222222222"
	oldBase = "3333333333333333333333333333333333333333"
)

func listedPR(number int, draft bool) string {
	return fmt.Sprintf(`{"number":%d,"title":"T","state":"open","draft":%t,"user":{"login":"o","type":"User"},"head":{"ref":"b","sha":%q,"repo":{"full_name":"o/r"}},"base":{"ref":"main","repo":{"full_name":"o/r"}}}`, number, draft, head)
}

// cloudGH answers what a cloud session can ask about PR 7, whose branch forked
// off main at mergeBase. Everything else, `gh pr` and GraphQL included, is
// refused, as GitHub refuses it there.
func cloudGH(list, mergeBase string) string {
	status := "diverged"
	if mergeBase == base {
		status = "ahead"
	}
	return fmt.Sprintf(`"api --paginate --slurp repos/o/r/pulls?state=open"*) echo '%s' ;;
"api repos/o/r/pulls/7") echo '{"node_id":"PR_x","state":"open","head":{"ref":"b","sha":"%s","repo":{"full_name":"o/r"}},"base":{"ref":"main","repo":{"default_branch":"main"}}}' ;;
"api repos/o/r/git/ref/heads%%2Fmain") echo '{"ref":"refs/heads/main","object":{"sha":"%s","type":"commit"}}' ;;
"api repos/o/r/compare/"*) echo '{"status":"%s","base_commit":{"sha":"%s"},"merge_base_commit":{"sha":"%s"}}' ;;
"api -X PUT repos/o/r/pulls/7/update-branch -f expected_head_sha=%s") echo '{}' ;;`,
		list, head, base, status, base, mergeBase, head)
}

func cloudRun(t *testing.T, ghCases string, flags ...string) (string, error) {
	t.Helper()
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	calls := fakeCommands(t, ghCases)
	t.Setenv("CLAUDE_CODE_REMOTE", "true")
	err := run(append([]string{"--repo", "o/r"}, flags...))
	return calls(), err
}

// BPR-09 and BPR-10: the ready pull request on the second page gets its base
// merged in when it is behind, then goes to safe-merge. The draft is left alone.
func TestCloudRun(t *testing.T) {
	list := "[[" + listedPR(8, true) + "],[" + listedPR(7, false) + "]]"
	for _, tc := range []struct {
		name, mergeBase string
		flags           []string
		wantUpdate      bool
		wantMerge       string
	}{
		{"behind", oldBase, nil, true, "safe-merge --pr 7 --repo o/r\n"},
		{"up to date", base, nil, false, "safe-merge --pr 7 --repo o/r\n"},
		{"behind, dry run", oldBase, []string{"--dry-run"}, false, "safe-merge --pr 7 --repo o/r --dry-run\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log, err := cloudRun(t, cloudGH(list, tc.mergeBase), tc.flags...)
			if err != nil {
				t.Fatal(err)
			}
			update, merge := strings.Index(log, "/update-branch"), strings.Index(log, tc.wantMerge)
			if (update >= 0) != tc.wantUpdate || merge < 0 || merge < update || strings.Count(log, "safe-merge") != 1 {
				t.Errorf("made these calls:\n%s", log)
			}
			if strings.Contains(log, "gh pr ") || strings.Contains(log, "graphql") || strings.Contains(log, "pulls/8") {
				t.Errorf("made these calls:\n%s", log)
			}
		})
	}
}

// BPR-05: a refused update is reported and the merge gates still decide.
func TestCloudRun_RefusedUpdateGoesOn(t *testing.T) {
	list := "[[" + listedPR(7, false) + "]]"
	log, err := cloudRun(t, strings.Replace(cloudGH(list, oldBase), "-X PUT", "-X NONE", 1))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log, "/update-branch") || !strings.Contains(log, "safe-merge --pr 7 --repo o/r\n") {
		t.Errorf("made these calls:\n%s", log)
	}
}

// BPR-10: a fork's branch and a protected one are not babysit-prs's to change,
// and safe-merge still decides about the pull request.
func TestCloudRun_LeavesBranchAlone(t *testing.T) {
	gh := cloudGH("[["+listedPR(7, false)+"]]", oldBase)
	for name, change := range map[string][2]string{
		"fork":      {`"repo":{"full_name":"o/r"}},"base":{"ref":"main","repo":{"default_branch"`, `"repo":{"full_name":"x/r"}},"base":{"ref":"main","repo":{"default_branch"`},
		"protected": {`"node_id":"PR_x","state":"open","head":{"ref":"b"`, `"node_id":"PR_x","state":"open","head":{"ref":"master"`},
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(gh, change[0]) {
				t.Fatalf("%s is not in %s", change[0], gh)
			}
			log, err := cloudRun(t, strings.Replace(gh, change[0], change[1], 1))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(log, "update-branch") || !strings.Contains(log, "safe-merge --pr 7 --repo o/r\n") {
				t.Errorf("made these calls:\n%s", log)
			}
		})
	}
}

// BPR-11: a cloud session keeps to the same authors and branches.
func TestCloudRun_LeavesOthersAlone(t *testing.T) {
	const user, headRepo = `"user":{"login":"o","type":"User"}`, `"repo":{"full_name":"o/r"}},"base"`
	for _, tc := range []struct {
		name, from, to string
		wantMerge      bool
	}{
		{"owner", user, user, true},
		{"Dependabot", user, `"user":{"login":"dependabot[bot]","type":"Bot"}`, true},
		{"account named dependabot", user, `"user":{"login":"dependabot","type":"User"}`, false},
		{"stranger", user, `"user":{"login":"someone","type":"User"}`, false},
		{"no author", user, `"user":null`, false},
		{"fork", headRepo, `"repo":{"full_name":"x/r"}},"base"`, false},
		{"head repository gone", headRepo, `"repo":null},"base"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := listedPR(7, false)
			if !strings.Contains(pr, tc.from) {
				t.Fatalf("%s is not in %s", tc.from, pr)
			}
			log, err := cloudRun(t, cloudGH("[["+strings.Replace(pr, tc.from, tc.to, 1)+"]]", oldBase))
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantMerge {
				if !strings.Contains(log, "/update-branch") || !strings.Contains(log, "safe-merge --pr 7 ") {
					t.Errorf("made these calls:\n%s", log)
				}
			} else if strings.Count(log, "\n") != 1 {
				t.Errorf("made these calls:\n%s", log)
			}
		})
	}
}

// BPR-02: the cap counts ready pull requests from every page.
func TestCloudRun_CapStops(t *testing.T) {
	list := "[[" + listedPR(9, false) + "],[" + listedPR(8, true) + "," + listedPR(7, false) + "]]"
	log, err := cloudRun(t, cloudGH(list, oldBase), "--cap", "1")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(log, "\n") != 1 {
		t.Errorf("made these calls:\n%s", log)
	}
}

// BPR-01: the limit counts merges, over every page.
func TestCloudRun_LimitCountsMerges(t *testing.T) {
	list := "[[" + listedPR(9, false) + "],[" + listedPR(7, false) + "]]"
	for _, tc := range []struct {
		name, unmergeable string
		flags             []string
		wantTried         int
	}{
		{"first merged", "", nil, 1},
		{"first not merged", "9", nil, 2},
		{"dry run", "", []string{"--dry-run"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FAKE_UNMERGEABLE", tc.unmergeable)
			log, err := cloudRun(t, cloudGH(list, oldBase), append(tc.flags, "--limit", "1")...)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(log, "safe-merge --pr"); got != tc.wantTried || !strings.Contains(log, "safe-merge --pr 9 ") {
				t.Errorf("tried %d pull requests, want %d:\n%s", got, tc.wantTried, log)
			}
		})
	}
}

// BPR-09: a list that may be incomplete stops the run before any change.
func TestCloudRun_IncompleteListStops(t *testing.T) {
	good := listedPR(7, false)
	for name, list := range map[string]string{
		"no pages":      `[]`,
		"page missing":  `[[` + good + `],null]`,
		"entry missing": `[[` + good + `,{}]]`,
		"no draft flag": `[[` + strings.Replace(good, `"draft":false,`, ``, 1) + `]]`,
	} {
		t.Run(name, func(t *testing.T) {
			log, err := cloudRun(t, cloudGH(list, oldBase))
			if err == nil || strings.Count(log, "\n") != 1 {
				t.Errorf("err = %v, calls:\n%s", err, log)
			}
		})
	}
	t.Run("late", func(t *testing.T) {
		old := cloudListTimeout
		cloudListTimeout = 200 * time.Millisecond
		t.Cleanup(func() { cloudListTimeout = old })
		log, err := cloudRun(t, `"api "*) exec sleep 20 ;;`)
		if err == nil || !strings.Contains(err.Error(), "timed out") || strings.Count(log, "\n") != 1 {
			t.Errorf("err = %v, calls:\n%s", err, log)
		}
	})
	t.Run("refused", func(t *testing.T) {
		log, err := cloudRun(t, `none) ;;`)
		if err == nil || strings.Count(log, "\n") != 1 {
			t.Errorf("err = %v, calls:\n%s", err, log)
		}
	})
}
