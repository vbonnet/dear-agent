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
	"time"

	"github.com/vbonnet/dear-agent/internal/mergeloop"
	"github.com/vbonnet/dear-agent/internal/safegit"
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

const (
	geminiCleanLine    = "Gemini verdict: clean\n"
	geminiFindingsLine = "Gemini verdict: findings\n"
)

// reviewTime is when the first round of reviews is posted.
var reviewTime = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func codexSays(sha string) ghPost {
	return post(codexLogin, "<!-- codex-review-receipt:v1 -->\n\nCodex Review: Didn't find any major issues. Bravo.\n\n**Reviewed commit:** `"+sha[:10]+"`")
}

// codexFinds is what Codex posts, as a review, when it has suggestions.
func codexFinds(sha string) ghPost {
	return inState(stateCommented, post(codexLogin, "<!-- codex-review-receipt:v1 -->\n\n\n### 💡 Codex Review\n\nHere are some automated review suggestions for this pull request.\n\n**Reviewed commit:** `"+sha[:10]+"`\n"))
}

// codexRunIs is the comment that Codex keeps up to date about its latest run.
func codexRunIs(status string) ghPost {
	return post(codexLogin, `<!-- codex-pull-request-review-summary -->
<!-- codex-review-state:v1 {"code_review":{"commit_sha":"`+reviewedSHA+`","has_any_findings":null,"has_unresolved_findings":null,"status":"`+status+`"},"security_review":{"commit_sha":null,"has_any_findings":null,"has_unresolved_findings":null,"status":null}} -->

<details>
<summary><strong>Codex Review Summary</strong></summary>`)
}

func geminiSays(login, sha, verdict string) ghPost {
	return inState(stateCommented, post(login, "Reviewed head: "+sha+"\n\nGemini review\n"+verdict))
}

func post(login, body string) ghPost {
	p := ghPost{Body: body, CreatedAt: reviewTime}
	p.User.Login = login
	if strings.HasSuffix(login, "[bot]") {
		p.User.Type = "Bot"
	}
	return p
}

// inState turns a post into a review.
func inState(state string, p ghPost) ghPost {
	p.State, p.SubmittedAt, p.CreatedAt = state, reviewTime, time.Time{}
	return p
}

func untimed(p ghPost) ghPost {
	p.CreatedAt, p.SubmittedAt = time.Time{}, time.Time{}
	return p
}

// later moves a post to n minutes after the first round.
func later(n int, p ghPost) ghPost {
	at := reviewTime.Add(time.Duration(n) * time.Minute)
	if p.State == "" {
		p.CreatedAt = at
	} else {
		p.SubmittedAt = at
	}
	return p
}

func TestMissingReviews(t *testing.T) {
	codex := codexSays(reviewedSHA)
	user := codex
	user.User.Type = "User"
	broken := post(codexLogin, "<!-- codex-review-receipt:v1 -->")
	request := inState(stateChangesRequested, post(codexLogin, "Please revise."))
	gemini := geminiSays("owner", reviewedSHA, geminiCleanLine)
	ownerAsks := inState(stateChangesRequested, post("Owner", "Please wait."))
	ownerApproves := inState(stateApproved, post("Owner", ""))
	holdsFor := func(names ...string) []string { return names }

	for name, tc := range map[string]struct {
		comments, reviews []ghPost
		head              string // empty: the reviewed commit
		dependabot        bool
		want              []string
	}{
		"both reviewed the head":                {[]ghPost{codex}, []ghPost{gemini}, "", false, nil},
		"only main moved since":                 {[]ghPost{codex}, []ghPost{gemini}, updatedSHA, false, nil},
		"the same lines landed in other code":   {[]ghPost{codex}, []ghPost{gemini}, movedSHA, false, holdsFor("Codex", "Gemini")},
		"new code was pushed after the reviews": {[]ghPost{codex}, []ghPost{gemini}, changedSHA, false, holdsFor("Codex", "Gemini")},
		"nobody reviewed":                       {nil, nil, "", false, holdsFor("Codex", "Gemini")},
		"Dependabot has its own rule":           {nil, nil, "", true, nil},

		"Codex only found problems":             {nil, []ghPost{gemini, codexFinds(reviewedSHA)}, "", false, holdsFor("Codex")},
		"Codex login on a non-bot":              {[]ghPost{user}, []ghPost{gemini}, "", false, holdsFor("Codex")},
		"Codex receipt cut short":               {[]ghPost{codex, later(1, broken)}, []ghPost{gemini}, "", false, holdsFor("Codex")},
		"Codex requested changes in plain text": {[]ghPost{codex}, []ghPost{gemini, later(1, request)}, "", false, holdsFor("Codex")},
		"Codex found problems later":            {[]ghPost{codex}, []ghPost{gemini, later(1, codexFinds(reviewedSHA))}, "", false, holdsFor("Codex")},
		"Codex was clean later":                 {[]ghPost{later(1, codex)}, []ghPost{gemini, codexFinds(reviewedSHA)}, "", false, nil},
		"Codex gave both answers in one second": {[]ghPost{codex}, []ghPost{gemini, codexFinds(reviewedSHA)}, "", false, holdsFor("Codex")},
		"Codex gave one answer twice":           {[]ghPost{codex, codex}, []ghPost{gemini}, "", false, nil},
		"Codex's later answer names no commit":  {[]ghPost{codex, later(1, post(codexLogin, "Codex Review: Didn't find any major issues."))}, []ghPost{gemini}, "", false, holdsFor("Codex")},
		"Codex's later answer has no time":      {[]ghPost{codex}, []ghPost{gemini, untimed(codexFinds(reviewedSHA))}, "", false, holdsFor("Codex")},
		"Codex is looking again":                {[]ghPost{codexRunIs("running"), codex}, []ghPost{gemini}, "", false, holdsFor("Codex")},
		"Codex's latest run completed":          {[]ghPost{codexRunIs("completed"), codex}, []ghPost{gemini}, "", false, nil},
		"Codex's finding was dismissed":         {[]ghPost{codex}, []ghPost{gemini, later(1, inState("DISMISSED", codexFinds(reviewedSHA)))}, "", false, nil},
		"Codex said something else later":       {[]ghPost{codex, later(1, post(codexLogin, "Starting coding tasks from PR comments is currently unavailable."))}, []ghPost{gemini}, "", false, nil},
		"a stranger posted as Codex":            {[]ghPost{post("codex-connector", codex.Body)}, []ghPost{gemini}, "", false, holdsFor("Codex")},
		"a stranger posted a finding as Codex":  {[]ghPost{codex}, []ghPost{gemini, later(1, inState(stateCommented, post("codex-connector", codexFinds(reviewedSHA).Body)))}, "", false, nil},

		"Gemini found problems":                         {[]ghPost{codex}, []ghPost{geminiSays("owner", reviewedSHA, geminiFindingsLine)}, "", false, holdsFor("Gemini")},
		"Gemini's review has no verdict":                {[]ghPost{codex}, []ghPost{geminiSays("owner", reviewedSHA, "Changes needed.")}, "", false, holdsFor("Gemini")},
		"Gemini's review has two verdicts":              {[]ghPost{codex}, []ghPost{geminiSays("owner", reviewedSHA, geminiCleanLine+geminiFindingsLine)}, "", false, holdsFor("Gemini")},
		"Gemini found problems later":                   {[]ghPost{codex}, []ghPost{gemini, later(1, geminiSays("owner", reviewedSHA, geminiFindingsLine))}, "", false, holdsFor("Gemini")},
		"Gemini's later review has no verdict":          {[]ghPost{codex}, []ghPost{gemini, later(1, geminiSays("owner", reviewedSHA, "Changes needed."))}, "", false, holdsFor("Gemini")},
		"Gemini was clean later, listed first":          {[]ghPost{codex}, []ghPost{later(1, gemini), geminiSays("owner", reviewedSHA, geminiFindingsLine)}, "", false, nil},
		"Gemini gave both answers in one second":        {[]ghPost{codex}, []ghPost{geminiSays("owner", reviewedSHA, geminiFindingsLine), gemini}, "", false, holdsFor("Gemini")},
		"the Gemini review was dismissed":               {[]ghPost{codex}, []ghPost{inState("DISMISSED", gemini)}, "", false, holdsFor("Gemini")},
		"the Gemini review is a draft":                  {[]ghPost{codex}, []ghPost{inState("PENDING", gemini)}, "", false, holdsFor("Gemini")},
		"a stranger posted the Gemini review":           {[]ghPost{codex}, []ghPost{geminiSays("stranger", reviewedSHA, geminiCleanLine)}, "", false, holdsFor("Gemini")},
		"the workflow approved for Gemini":              {[]ghPost{codex}, []ghPost{inState(stateApproved, geminiSays(workflowLogin, reviewedSHA, geminiCleanLine))}, "", false, nil},
		"the workflow later requested changes":          {[]ghPost{codex}, []ghPost{gemini, later(1, inState(stateChangesRequested, geminiSays(workflowLogin, reviewedSHA, geminiFindingsLine)))}, "", false, holdsFor("Gemini")},
		"the workflow requested changes and said clean": {[]ghPost{codex}, []ghPost{inState(stateChangesRequested, geminiSays(workflowLogin, reviewedSHA, geminiCleanLine))}, "", false, holdsFor("Gemini")},
		"the workflow requested changes in other words": {[]ghPost{codex}, []ghPost{gemini, later(1, inState(stateChangesRequested, post(workflowLogin, "Not yet.")))}, "", false, holdsFor("Gemini")},

		"the owner requested changes":                 {[]ghPost{codex}, []ghPost{gemini, later(1, ownerAsks)}, "", false, holdsFor(ownerHold)},
		"a clean workflow verdict after the owner's":  {[]ghPost{codex}, []ghPost{ownerAsks, later(1, inState(stateApproved, geminiSays(workflowLogin, reviewedSHA, geminiCleanLine)))}, "", false, holdsFor(ownerHold)},
		"a clean Gemini run from the owner's account": {[]ghPost{codex}, []ghPost{ownerAsks, later(1, gemini)}, "", false, holdsFor(ownerHold)},
		"the owner approved later":                    {[]ghPost{codex}, []ghPost{gemini, ownerAsks, later(1, ownerApproves)}, "", false, nil},
		"the owner approved earlier":                  {[]ghPost{codex}, []ghPost{gemini, ownerApproves, later(1, ownerAsks)}, "", false, holdsFor(ownerHold)},
		"the owner did both in one second":            {[]ghPost{codex}, []ghPost{gemini, ownerAsks, ownerApproves}, "", false, holdsFor(ownerHold)},
		"the owner's request has no time":             {[]ghPost{codex}, []ghPost{gemini, untimed(ownerAsks), later(1, ownerApproves)}, "", false, holdsFor(ownerHold)},
		"the owner's request was dismissed":           {[]ghPost{codex}, []ghPost{gemini, later(1, inState("DISMISSED", ownerAsks))}, "", false, nil},
		"someone else approved after the owner's":     {[]ghPost{codex}, []ghPost{gemini, ownerAsks, later(1, inState(stateApproved, post("stranger", "")))}, "", false, holdsFor(ownerHold)},
		"the owner held a Dependabot update":          {nil, []ghPost{ownerAsks}, "", true, holdsFor(ownerHold)},
		"a stranger requested changes":                {[]ghPost{codex}, []ghPost{gemini, later(1, inState(stateChangesRequested, post("stranger", "No.")))}, "", false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			fakeReviewAPI(t, tc.comments, tc.reviews)
			if tc.head == "" {
				tc.head = reviewedSHA
			}
			got, err := ghReviewGate{}.MissingReviews(context.Background(), "owner/repo",
				mergeloop.PR{Number: 7, HeadSHA: tc.head, BaseRefName: "main", FromDependabot: tc.dependabot})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("missing %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLatestGeminiReview(t *testing.T) {
	clean := geminiSays("owner", reviewedSHA, geminiCleanLine)
	clean.CommitID = reviewedSHA
	wrong, user := clean, clean
	wrong.CommitID = changedSHA
	user.User.Login, user.User.Type = workflowLogin, "User"
	for name, next := range map[string]ghPost{
		"wrong commit":  wrong,
		"short head":    geminiSays("owner", reviewedSHA[:10], geminiFindingsLine),
		"short clean":   geminiSays("owner", reviewedSHA[:10], geminiCleanLine),
		"extra suffix":  geminiSays("owner", reviewedSHA+"a", geminiCleanLine),
		"contradiction": geminiSays("owner", reviewedSHA, geminiCleanLine+"Gemini verdict: findings (see above)"),
		"indented":      geminiSays("owner", reviewedSHA, geminiCleanLine+"  "+geminiFindingsLine),
		"two heads":     geminiSays("owner", reviewedSHA, "Reviewed head: "+changedSHA+"\n"+geminiCleanLine),
		"no head":       inState(stateCommented, post("owner", geminiFindingsLine)),
		"not a bot":     user,
	} {
		t.Run(name, func(t *testing.T) {
			fakeReviewAPI(t, []ghPost{codexSays(reviewedSHA)}, []ghPost{clean, later(1, next)})
			pr := mergeloop.PR{Number: 7, BaseRefName: "main", HeadSHA: reviewedSHA}
			got, err := (ghReviewGate{}).MissingReviews(t.Context(), "owner/repo", pr)
			if err != nil || !reflect.DeepEqual(got, []string{"Gemini"}) {
				t.Fatalf("missing %v, error %v, want Gemini", got, err)
			}
		})
	}
}

// One pull request goes through three passes of the loop: approved, held by a
// newer answer, and approved again.
func TestLoopFollowsTheNewestReview(t *testing.T) {
	workflowApproves := inState(stateApproved, geminiSays(workflowLogin, reviewedSHA, geminiCleanLine))
	codex := codexSays(reviewedSHA)

	for name, tc := range map[string]struct {
		hold, fresh  ghPost
		freshIsCodex bool
	}{
		"the workflow requests changes": {
			hold:  inState(stateChangesRequested, geminiSays(workflowLogin, reviewedSHA, geminiFindingsLine)),
			fresh: workflowApproves,
		},
		"Gemini finds a problem": {
			hold:  geminiSays("owner", reviewedSHA, geminiFindingsLine),
			fresh: geminiSays("owner", reviewedSHA, geminiCleanLine),
		},
		"Codex finds a problem": {hold: codexFinds(reviewedSHA), fresh: codex, freshIsCodex: true},
	} {
		t.Run(name, func(t *testing.T) {
			comments, reviews := []ghPost{codex}, []ghPost{workflowApproves}
			if got := loopMerges(t, comments, reviews); got != 1 {
				t.Fatalf("with clean reviews the loop merged %d times, want 1", got)
			}
			reviews = append(reviews, later(1, tc.hold))
			if got := loopMerges(t, comments, reviews); got != 0 {
				t.Fatalf("after the newer finding the loop merged %d times, want 0", got)
			}
			if tc.freshIsCodex {
				comments = append(comments, later(2, tc.fresh))
			} else {
				reviews = append(reviews, later(2, tc.fresh))
			}
			if got := loopMerges(t, comments, reviews); got != 1 {
				t.Fatalf("after a fresh clean review the loop merged %d times, want 1", got)
			}
		})
	}
}

// An automated clean review does not end a hold that a person placed.
func TestLoopKeepsTheOwnersHold(t *testing.T) {
	workflowApproves := inState(stateApproved, geminiSays(workflowLogin, reviewedSHA, geminiCleanLine))
	comments, reviews := []ghPost{codexSays(reviewedSHA)}, []ghPost{workflowApproves}
	for _, step := range []struct {
		name   string
		review ghPost
		merges int
	}{
		{"the owner requests changes", inState(stateChangesRequested, post("owner", "Please wait.")), 0},
		{"the workflow approves again", workflowApproves, 0},
		{"the owner approves", inState(stateApproved, post("owner", "")), 1},
	} {
		reviews = append(reviews, later(len(reviews), step.review))
		if got := loopMerges(t, comments, reviews); got != step.merges {
			t.Fatalf("after %s the loop merged %d times, want %d", step.name, got, step.merges)
		}
	}
}

// loopMerges runs one pass over a green pull request with these reviews, and
// returns how often it reached the merger.
func loopMerges(t *testing.T, comments, reviews []ghPost) int {
	t.Helper()
	fakeReviewAPI(t, comments, reviews)
	tracker, err := mergeloop.LoadTracker("owner/repo", filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	merger := &recordingMerger{}
	d := &mergeloop.Driver{
		Repo: "owner/repo", Policy: mergeloop.NewPolicy(), Tracker: tracker,
		Deps: mergeloop.Deps{
			Lister: onePR{Number: 7, HeadSHA: reviewedSHA, BaseRefName: "main", Mergeable: "MERGEABLE", MergeStateStatus: "CLEAN",
				Checks: []mergeloop.Check{{Name: "ci", Verdict: mergeloop.CheckPass, Required: true}}},
			Merger: merger, Reviews: ghReviewGate{},
			Clock: func() time.Time { return reviewTime.Add(time.Hour) },
			Audit: func(mergeloop.AuditEvent) {},
		},
	}
	if _, err := d.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	return len(merger.heads)
}

type onePR mergeloop.PR

func (p onePR) ListOpen(context.Context, string, int) ([]mergeloop.PR, error) {
	return []mergeloop.PR{mergeloop.PR(p)}, nil
}

type recordingMerger struct{ heads []string }

func (m *recordingMerger) Merge(_ context.Context, _ string, pr mergeloop.PR) error {
	m.heads = append(m.heads, pr.HeadSHA)
	return nil
}

func TestIncompleteReviewHistory(t *testing.T) {
	pr := mergeloop.PR{Number: 7, HeadSHA: reviewedSHA, BaseRefName: "main", FromDependabot: true}
	for _, item := range []string{"null", "{}", `{"state":"CHANGES_REQUESTED"}`, `{"user":{"login":"owner"}}`} {
		installCloudGH(t, map[string]string{callCloudReviews(7): "[[],[" + item + "]]"})
		if _, err := (ghReviewGate{}).MissingReviews(t.Context(), "owner/repo", pr); err == nil {
			t.Errorf("accepted %s as evidence of no owner hold", item)
		}
	}
}

func TestMissingReviewsReportsAnUnreadableAnswer(t *testing.T) {
	installMergeLoopFakeGH(t, "echo offline >&2; exit 1")
	if _, err := (ghReviewGate{}).MissingReviews(context.Background(), "owner/repo", mergeloop.PR{Number: 7, HeadSHA: reviewedSHA, BaseRefName: "main"}); err == nil {
		t.Fatal("an unreadable answer must not look like a reviewed pull request")
	}
}

// An update from main can bring commits into a stacked pull request that its
// target branch lacks. Against main nothing changed, so only a comparison with
// the target shows them.
func TestMissingReviewsComparesWithTheTargetBranch(t *testing.T) {
	fakeReviewAPI(t, []ghPost{codexSays(reviewedSHA)}, []ghPost{geminiSays("owner", reviewedSHA, geminiCleanLine)})
	pr := mergeloop.PR{Number: 7, HeadSHA: updatedSHA, BaseRefName: "feat/parent"}
	got, err := ghReviewGate{}.MissingReviews(context.Background(), "owner/repo", pr)
	if want := []string{"Codex", "Gemini"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("missing %v (error %v), want %v", got, err, want)
	}

	pr.BaseRefName = ""
	if _, err := (ghReviewGate{}).MissingReviews(context.Background(), "owner/repo", pr); err == nil {
		t.Error("a pull request without a known target must not look reviewed")
	}
}

// The head alone doesn't say what a pull request brings in: pointed at another
// branch, the same commit can also carry commits that nobody reviewed.
func TestMissingReviewsAfterTheBaseMoved(t *testing.T) {
	codex := codexSays(reviewedSHA)
	gemini := geminiSays("owner", reviewedSHA, geminiCleanLine)
	both := []string{"Codex", "Gemini"}
	moved := func(name string, minute int) ghEvent {
		return ghEvent{Event: name, CreatedAt: reviewTime.Add(time.Duration(minute) * time.Minute)}
	}
	// Codex's status says clean and was last edited after the base moved.
	edited := post(codexLogin, fmt.Sprintf(`<!-- codex-pull-request-review-summary -->
<!-- codex-review-state:v1 {"code_review":{"commit_sha":%q,"has_any_findings":false,"has_unresolved_findings":false,"status":"completed"},"security_review":null} -->`, reviewedSHA))
	edited.UpdatedAt = reviewTime.Add(5 * time.Minute)

	for name, tc := range map[string]struct {
		events            []ghEvent
		comments, reviews []ghPost
		want              []string
	}{
		"never":                    {[]ghEvent{moved("ready_for_review", 1)}, []ghPost{codex}, []ghPost{gemini}, nil},
		"to another branch":        {[]ghEvent{moved("base_ref_changed", 1)}, []ghPost{codex}, []ghPost{gemini}, both},
		"when its parent merged":   {[]ghEvent{moved("automatic_base_change_succeeded", 1)}, []ghPost{codex}, []ghPost{gemini}, both},
		"when the base was forced": {[]ghEvent{moved("base_ref_force_pushed", 1)}, []ghPost{codex}, []ghPost{gemini}, both},
		"in the same second":       {[]ghEvent{moved("base_ref_changed", 0)}, []ghPost{codex}, []ghPost{gemini}, both},
		"before both reviews":      {[]ghEvent{moved("base_ref_changed", -1)}, []ghPost{codex}, []ghPost{gemini}, nil},
		"twice, listed backwards":  {[]ghEvent{moved("base_ref_changed", 1), moved("base_ref_changed", -1)}, []ghPost{codex}, []ghPost{gemini}, both},
		"and Codex looked again":   {[]ghEvent{moved("base_ref_changed", 1)}, []ghPost{codex, later(2, codex)}, []ghPost{gemini}, []string{"Gemini"}},
		"and both looked again":    {[]ghEvent{moved("base_ref_changed", 1)}, []ghPost{edited, later(2, codex)}, []ghPost{later(2, gemini)}, nil},
		"and only Codex's status was edited since": {[]ghEvent{moved("base_ref_changed", 1)}, []ghPost{edited, codex}, []ghPost{later(2, gemini)},
			[]string{"Codex"}},
	} {
		t.Run(name, func(t *testing.T) {
			fakeReviewAPI(t, tc.comments, tc.reviews)
			serveEvents(t, tc.events)
			got, err := ghReviewGate{}.MissingReviews(t.Context(), "owner/repo", mergeloop.PR{Number: 7, HeadSHA: reviewedSHA, BaseRefName: "main"})
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("missing %v (error %v), want %v", got, err, tc.want)
			}
		})
	}

	fakeReviewAPI(t, []ghPost{codex}, []ghPost{gemini})
	serveEvents(t, []ghEvent{{Event: "base_ref_changed"}})
	if _, err := (ghReviewGate{}).MissingReviews(t.Context(), "owner/repo", mergeloop.PR{Number: 7, HeadSHA: reviewedSHA, BaseRefName: "main"}); err == nil {
		t.Error("a move without a time must not look reviewed")
	}
}

func TestReviewHistoryMustIncludeAnEventList(t *testing.T) {
	fakeReviewAPI(t, []ghPost{codexSays(reviewedSHA)}, []ghPost{geminiSays("owner", reviewedSHA, geminiCleanLine)})
	pr := mergeloop.PR{Number: 7, HeadSHA: reviewedSHA, BaseRefName: "main"}
	for _, history := range []string{"null", "[]", "[null]", "[[{}]]", "[[],null]", "[[null]]"} {
		t.Setenv("EVENTS", history)
		if _, err := (ghReviewGate{}).MissingReviews(t.Context(), "owner/repo", pr); err == nil {
			t.Errorf("unreadable event history %s accepted", history)
		}
	}
	t.Setenv("EVENTS", "[[]]")
	if missing, err := (ghReviewGate{}).MissingReviews(t.Context(), "owner/repo", pr); err != nil || len(missing) != 0 {
		t.Fatalf("empty event list: missing %v, error %v", missing, err)
	}
}

// serveEvents makes fakeReviewAPI list these events, the last on a page of its own.
func serveEvents(t *testing.T, events []ghEvent) {
	t.Helper()
	last := len(events) - 1
	data, err := json.Marshal([][]ghEvent{events[:last], events[last:]})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("EVENTS", string(data))
}

// The gate depends on what the lister asks GitHub for.
func TestListOpenCarriesWhatTheReviewGateNeeds(t *testing.T) {
	installMergeLoopFakeGH(t, `
case "$*" in
  "pr list "*headRefOid*baseRefName*author*) printf '%s\n' '[{"number":7,"headRefOid":"abc","baseRefName":"main","author":{"login":"app/dependabot"}}]' ;;
  *) echo "unexpected: $*" >&2; exit 2 ;;
esac`)
	lister := &ghLister{files: noChangedFiles, project: func(context.Context, int, string) ([]safegit.RequiredCheck, error) {
		return nil, nil
	}}
	prs, err := lister.ListOpen(context.Background(), "owner/repo", 50)
	if err != nil || len(prs) != 1 {
		t.Fatalf("ListOpen() = %v, error %v, want one pull request", prs, err)
	}
	if pr := prs[0]; pr.HeadSHA != "abc" || pr.BaseRefName != "main" || !pr.FromDependabot {
		t.Errorf("listed head %q, base %q, from Dependabot %v", pr.HeadSHA, pr.BaseRefName, pr.FromDependabot)
	}
}

// fakeReviewAPI serves the posts, and each commit's change against main. Against
// feat/parent every commit changes something else.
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
		pages := [][]ghPost{{}, append([]ghPost{}, posts...)}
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
  repos/owner/repo/issues/7/events*) printf '%%s\n' "${EVENTS:-[[]]}" ;;
  repos/owner/repo/pulls/7/reviews*) cat %[1]s/reviews ;;
  repos/owner/repo/git/ref/heads%%2Fmain) echo ffffffffffffffffffffffffffffffffffffffff ;;
  repos/owner/repo/git/ref/heads%%2Ffeat%%2Fparent) echo eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee ;;
  repos/owner/repo/compare/ffffffffffffffffffffffffffffffffffffffff...*) sha="${last##*...}"; cat "%[1]s/$(printf %%.10s "$sha")" ;;
  repos/owner/repo/compare/eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee...*) echo "diff --git a/$last b/$last" ;;
  *) echo "unexpected: $*" >&2; exit 2 ;;
esac`, dir))
}
