package safegit

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

const callOpenPRs = "api --paginate --slurp repos/o/r/pulls?state=open&sort=created&direction=desc&per_page=100"

func openPull(number int) string {
	return fmt.Sprintf(`{"number":%d,"title":"T","state":"open","draft":false,"user":{"login":"o","type":"User"},
		"head":{"ref":"feature","sha":%q,"repo":{"full_name":"O/r"}},"base":{"ref":"main","repo":{"full_name":"o/r"}}}`,
		number, cloudHead)
}

// SAFEGIT-52: every page counts, and each author and origin reads as it does in
// `gh pr list`.
func TestCloudOpenPRs(t *testing.T) {
	change := func(number int, old, new string) string {
		t.Helper()
		pull := openPull(number)
		if !strings.Contains(pull, old) {
			t.Fatalf("%q is not in %s", old, pull)
		}
		return strings.Replace(pull, old, new, 1)
	}
	log := cloudGH(t, map[string]string{callOpenPRs: "[[" + strings.Join([]string{
		openPull(9),
		change(8, `{"login":"o","type":"User"}`, `{"login":"dependabot[bot]","type":"Bot"}`),
		change(7, `"draft":false`, `"draft":true`),
	}, ",") + "],[" + strings.Join([]string{
		change(6, `{"full_name":"O/r"}`, `{"full_name":"x/r"}`),
		change(5, `{"full_name":"O/r"}`, `null`),
		change(4, `{"full_name":"O/r"}`, `{}`),
		change(3, `{"login":"o","type":"User"}`, `null`),
	}, ",") + "]]"})
	prs, err := CloudOpenPRs(context.Background(), "o/r")
	if err != nil {
		t.Fatal(err)
	}
	want := []CloudPR{
		{Number: 9, Author: "o"},
		{Number: 8, Author: "app/dependabot"},
		{Number: 7, Author: "o", IsDraft: true},
		{Number: 6, Author: "o", IsCrossRepository: true},
		{Number: 5, Author: "o", IsCrossRepository: true},
		{Number: 4, Author: "o", IsCrossRepository: true},
		{Number: 3},
	}
	if len(prs) != len(want) {
		t.Fatalf("got %d pull requests, want %d", len(prs), len(want))
	}
	for i := range want {
		want[i].Title, want[i].HeadRefName, want[i].HeadRefOid, want[i].BaseRefName = "T", "feature", cloudHead, "main"
		if prs[i] != want[i] {
			t.Errorf("pull request %d = %+v, want %+v", i, prs[i], want[i])
		}
	}
	if calls := readFreshnessCalls(t, log); strings.Count(calls, "\n") != 1 {
		t.Errorf("want one call, got %s", calls)
	}
}

func TestCloudOpenPRsEmpty(t *testing.T) {
	cloudGH(t, map[string]string{callOpenPRs: `[[]]`})
	if prs, err := CloudOpenPRs(context.Background(), "o/r"); err != nil || len(prs) != 0 {
		t.Fatalf("got %v, %v", prs, err)
	}
}

// An incomplete list would read as fewer open pull requests than there are.
func TestCloudOpenPRsRefusesIncompleteReplies(t *testing.T) {
	good := openPull(9)
	for name, tc := range map[string]struct{ reply, want string }{
		"no pages":          {`[]`, "no pages"},
		"page without list": {`[[` + good + `],null]`, "page 2 has no list"},
		"not a list":        {`{"message":"x"}`, "parsing reply"},
		"no number":         {`[[` + strings.Replace(good, `"number":9`, `"number":0`, 1) + `]]`, "has no number"},
		"listed twice":      {`[[` + good + `],[` + good + `]]`, "listed twice"},
		"closed":            {`[[` + strings.Replace(good, `"open"`, `"closed"`, 1) + `]]`, "is not open"},
		"no draft flag":     {`[[` + strings.Replace(good, `"draft":false,`, ``, 1) + `]]`, "missing its draft flag"},
		"no head branch":    {`[[` + strings.Replace(good, `"feature"`, `""`, 1) + `]]`, "head or base"},
		"bad head":          {`[[` + strings.Replace(good, cloudHead, `abc`, 1) + `]]`, "head or base"},
		"no base":           {`[[` + strings.Replace(good, `"ref":"main"`, `"ref":""`, 1) + `]]`, "head or base"},
	} {
		t.Run(name, func(t *testing.T) {
			cloudGH(t, map[string]string{callOpenPRs: tc.reply})
			prs, err := CloudOpenPRs(context.Background(), "o/r")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, %v, want an error with %q", prs, err, tc.want)
			}
		})
	}
	t.Run("refused", func(t *testing.T) {
		cloudGH(t, nil)
		if _, err := CloudOpenPRs(context.Background(), "o/r"); err == nil {
			t.Fatal("a refused list must be an error")
		}
	})
}
