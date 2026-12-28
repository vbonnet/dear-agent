package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/mergeloop"
)

var (
	reviewedSHA = strings.Repeat("a", 40)
	updatedSHA  = strings.Repeat("b", 40) // the same files after an update from main
	movedSHA    = strings.Repeat("d", 40) // the same lines, in another function
	changedSHA  = strings.Repeat("c", 40) // new code on top
)

const reviewedDiff = `diff --git a/x.go b/x.go
index 1111111..2222222 100644
--- a/x.go
+++ b/x.go
@@ -3,2 +3,3 @@ func x() {
 	one()
+	two()
 }
`

func codexSays(sha string) ghPost {
	return post(codexLogin, "Codex Review: Didn't find any major issues. Bravo.\n\n**Reviewed commit:** `"+sha[:10]+"`")
}

func geminiSays(login, sha, verdict string) ghPost {
	p := post(login, "Reviewed head: "+sha+"\n\nGemini review\n"+verdict)
	p.State = "COMMENTED"
	return p
}

func post(login, body string) ghPost {
	var p ghPost
	p.User.Login, p.Body = login, body
	return p
}

func TestMissingReviews(t *testing.T) {
	const clean = "Gemini verdict: clean\n"
	inState := func(state string) []ghPost {
		p := geminiSays("owner", reviewedSHA, clean)
		p.State = state
		return []ghPost{p}
	}
	both := func(sha string) ([]ghPost, []ghPost) {
		return []ghPost{codexSays(sha)}, []ghPost{geminiSays("owner", sha, clean)}
	}
	codex, gemini := both(reviewedSHA)

	for name, tc := range map[string]struct {
		comments, reviews []ghPost
		head              string
		dependabot        bool
		want              []string
	}{
		"both reviewed the head":                {codex, gemini, reviewedSHA, false, nil},
		"only main moved since":                 {codex, gemini, updatedSHA, false, nil},
		"the same lines landed in other code":   {codex, gemini, movedSHA, false, []string{"Codex", "Gemini"}},
		"new code was pushed after the reviews": {codex, gemini, changedSHA, false, []string{"Codex", "Gemini"}},
		"nobody reviewed":                       {nil, nil, reviewedSHA, false, []string{"Codex", "Gemini"}},
		"Dependabot has its own rule":           {nil, nil, reviewedSHA, true, nil},
		"Gemini found problems":                 {codex, []ghPost{geminiSays("owner", reviewedSHA, "Gemini verdict: findings\n")}, reviewedSHA, false, []string{"Gemini"}},
		"Gemini review has no verdict":          {codex, []ghPost{geminiSays("owner", reviewedSHA, "Changes needed.")}, reviewedSHA, false, []string{"Gemini"}},
		"Gemini review has two verdicts":        {codex, []ghPost{geminiSays("owner", reviewedSHA, clean+"Gemini verdict: findings\n")}, reviewedSHA, false, []string{"Gemini"}},
		"a later Gemini review found problems":  {codex, append(gemini[:1:1], geminiSays("owner", reviewedSHA, "Gemini verdict: findings\n")), reviewedSHA, false, []string{"Gemini"}},
		"a later Gemini review has no verdict":  {codex, append(gemini[:1:1], geminiSays("owner", reviewedSHA, "Changes needed.")), reviewedSHA, false, []string{"Gemini"}},
		"the Gemini review was dismissed":       {codex, inState("DISMISSED"), reviewedSHA, false, []string{"Gemini"}},
		"the Gemini review is a draft":          {codex, inState("PENDING"), reviewedSHA, false, []string{"Gemini"}},
		"a stranger posted the Gemini review":   {codex, []ghPost{geminiSays("stranger", reviewedSHA, clean)}, reviewedSHA, false, []string{"Gemini"}},
		"a stranger posted as Codex":            {[]ghPost{post("codex-connector", codex[0].Body)}, gemini, reviewedSHA, false, []string{"Codex"}},
	} {
		t.Run(name, func(t *testing.T) {
			fakeReviewAPI(t, tc.comments, tc.reviews)
			got, err := ghReviewGate{}.MissingReviews(context.Background(), "owner/repo",
				mergeloop.PR{Number: 7, HeadSHA: tc.head, FromDependabot: tc.dependabot})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("missing %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMissingReviewsReportsAnUnreadableAnswer(t *testing.T) {
	installMergeLoopFakeGH(t, "echo offline >&2; exit 1")
	if _, err := (ghReviewGate{}).MissingReviews(context.Background(), "owner/repo", mergeloop.PR{Number: 7, HeadSHA: reviewedSHA}); err == nil {
		t.Fatal("an unreadable answer must not look like a reviewed pull request")
	}
}

// fakeReviewAPI serves the posts, and each commit's change against main.
func fakeReviewAPI(t *testing.T, comments, reviews []ghPost) {
	t.Helper()
	dir := t.TempDir()
	put := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, posts := range map[string][]ghPost{"comments": comments, "reviews": reviews} {
		// Two pages, so the newest post is not on the first one.
		pages := [][]ghPost{{}, posts}
		if len(posts) > 1 {
			pages = [][]ghPost{posts[:1], posts[1:]}
		}
		data, err := json.Marshal(pages)
		if err != nil {
			t.Fatal(err)
		}
		put(name, string(data))
	}
	put(reviewedSHA[:10], reviewedDiff)
	put(updatedSHA[:10], reviewedDiff)
	put(movedSHA[:10], strings.NewReplacer("1111111..2222222", "3333333..4444444", "@@ -3,2 +3,3 @@ func x() {", "@@ -30,2 +30,3 @@ func y() {").Replace(reviewedDiff))
	put(changedSHA[:10], strings.Replace(reviewedDiff, "two()", "three()", 1))
	installMergeLoopFakeGH(t, fmt.Sprintf(`
for last; do :; done
case "$last" in
  repos/owner/repo/issues/7/comments*) cat %[1]s/comments ;;
  repos/owner/repo/pulls/7/reviews*) cat %[1]s/reviews ;;
  repos/owner/repo/compare/HEAD...*) sha="${last##*...}"; cat "%[1]s/$(printf %%.10s "$sha")" ;;
  *) echo "unexpected: $*" >&2; exit 2 ;;
esac`, dir))
}
