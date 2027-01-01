package safegit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/pkg/reviewpersona"
)

// fakeReviews serves a pull request diff and answers persona reviews without a
// model. It counts how many reviews were asked for.
type fakeReviews struct {
	diff     string
	findings map[string][]reviewpersona.Finding // by persona ID
	err      error
	asked    []string
}

func useFakeReviews(t *testing.T, f *fakeReviews) {
	t.Helper()
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	diffFile := filepath.Join(t.TempDir(), "pr.diff")
	t.Setenv("PERSONA_DIFF", diffFile)
	t.Setenv("PERSONA_HEAD", freshnessHeadOID)
	f.setDiff(t, f.diff)
	installRequiredCheckFakeGH(t, `
case "$*" in
  "api -H Accept: application/vnd.github.diff repos/owner/repo/compare/`+freshnessBaseOID+"..."+freshnessHeadOID+`") cat "$PERSONA_DIFF" ;;
  *baseRefName*) printf '{"baseRefName":"main","headRefOid":"%s"}' "$PERSONA_HEAD" ;;
  *git/ref/heads*) printf '{"ref":"refs/heads/main","object":{"sha":"`+freshnessBaseOID+`","type":"commit"}}' ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
	original := newMergeReviewer
	t.Cleanup(func() { newMergeReviewer = original })
	newMergeReviewer = func() (personaReviewer, error) {
		return func(_ context.Context, p reviewpersona.Persona, _, content string) (reviewpersona.Review, error) {
			f.asked = append(f.asked, p.ID)
			if content != f.diff {
				return reviewpersona.Review{}, fmt.Errorf("reviewed %q, want the diff %q", content, f.diff)
			}
			return reviewpersona.Review{Persona: p.ID, Summary: "read it", Findings: f.findings[p.ID]}, f.err
		}, nil
	}
}

func (f *fakeReviews) setDiff(t *testing.T, diff string) {
	t.Helper()
	f.diff = diff
	if err := os.WriteFile(os.Getenv("PERSONA_DIFF"), []byte(diff), 0o600); err != nil {
		t.Fatal(err)
	}
}

var reviewedRevision = liveBaseSnapshot{Branch: "main", OID: freshnessBaseOID, HeadOID: freshnessHeadOID}

func (f *fakeReviews) check(ids ...string) error {
	_, err := checkRequiredPersonas(context.Background(), 7, "owner/repo", ids, reviewedRevision, time.Now())
	return err
}

func finding(severity, message string) []reviewpersona.Finding {
	return []reviewpersona.Finding{{Severity: severity, Message: message}}
}

func TestRequiredPersonasBlockOnMustFixFindings(t *testing.T) {
	cases := map[string]struct {
		findings map[string][]reviewpersona.Finding
		want     string // empty means the merge may go on
	}{
		"nothing found":          {nil, ""},
		"advice only":            {map[string][]reviewpersona.Finding{"qa-engineer": finding("medium", "add a test")}, ""},
		"high blocks":            {map[string][]reviewpersona.Finding{"security-engineer": finding("high", "token\nin a log")}, "security-engineer, HIGH: token in a log"},
		"critical blocks":        {map[string][]reviewpersona.Finding{"qa-engineer": finding("CRITICAL", "drops data")}, "qa-engineer, CRITICAL: drops data"},
		"a long finding is kept": {map[string][]reviewpersona.Finding{"qa-engineer": finding("HIGH", strings.Repeat("x", 900))}, strings.Repeat("x", maxFindingRunes) + "…"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := &fakeReviews{diff: "diff --git a/x b/x\n", findings: tc.findings}
			useFakeReviews(t, f)
			err := f.check("security-engineer", "qa-engineer")
			if len(f.asked) != 2 {
				t.Errorf("asked %v, want both personas even when the first one blocks", f.asked)
			}
			if tc.want == "" {
				if err != nil {
					t.Fatalf("blocked: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestRequiredPersonasReviewEachDiffOnce(t *testing.T) {
	f := &fakeReviews{diff: "diff --git a/x b/x\n+one\n", findings: map[string][]reviewpersona.Finding{"qa-engineer": finding("HIGH", "untested")}}
	useFakeReviews(t, f)
	for range 3 {
		if err := f.check("qa-engineer"); err == nil {
			t.Fatal("a recorded block stopped blocking")
		}
	}
	if len(f.asked) != 1 {
		t.Fatalf("asked %d times for one diff, want 1", len(f.asked))
	}

	f.findings = nil
	f.setDiff(t, "diff --git a/x b/x\n+one\n+test\n")
	if err := f.check("qa-engineer"); err != nil {
		t.Fatalf("the fixed diff is still blocked: %v", err)
	}
	if len(f.asked) != 2 {
		t.Errorf("a changed diff was not reviewed again")
	}
}

func TestPersonaReviewDigestFollowsItsInstructions(t *testing.T) {
	p := reviewpersona.Persona{ID: "qa-engineer", Focus: "tests"}
	before := personaReviewDigest("owner/repo", p, []byte("diff"))
	if personaReviewDigest("owner/other", p, []byte("diff")) == before {
		t.Error("a review of another repository was accepted")
	}
	p.Focus = "tests, but not for comments"
	if personaReviewDigest("owner/repo", p, []byte("diff")) == before {
		t.Error("correcting a persona's focus should ask for a new review")
	}
}

func TestRequiredPersonasBlockWhenTheReviewDoesNotRun(t *testing.T) {
	for name, cause := range map[string]error{
		"no sign-in": fmt.Errorf("%w (oauth: not signed in)", reviewpersona.ErrNoCredentials),
		"broken":     errors.New("claude CLI printed no result"),
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeReviews{diff: "diff --git a/x b/x\n", err: cause}
			useFakeReviews(t, f)
			for range 2 {
				err := f.check("security-engineer")
				if !errors.Is(err, errPersonaReviewIncomplete) || !strings.Contains(err.Error(), "security-engineer") {
					t.Fatalf("err = %v, want a review that did not run, naming the persona", err)
				}
			}
			if len(f.asked) != 2 {
				t.Errorf("a review that did not run was remembered as finished")
			}
		})
	}
}

func TestRecordedReviewIsCheckedBeforeItCounts(t *testing.T) {
	f := &fakeReviews{diff: "diff --git a/x b/x\n"}
	useFakeReviews(t, f)
	persona, err := reviewpersona.Lookup("qa-engineer")
	if err != nil {
		t.Fatal(err)
	}
	digest := personaReviewDigest("owner/repo", persona, []byte(f.diff))
	for name, stored := range map[string]reviewpersona.Review{
		"another persona":  {Persona: "tech-lead", Summary: "fine"},
		"says nothing":     {Persona: "qa-engineer"},
		"unknown severity": {Persona: "qa-engineer", Findings: finding("BLOCKER", "drops data")},
	} {
		f.asked = nil
		if err := recordPersonaReview(personaReviewRecord{Digest: digest, Review: stored}); err != nil {
			t.Fatal(err)
		}
		if err := f.check("qa-engineer"); err != nil || len(f.asked) != 1 {
			t.Errorf("%s: err = %v after %d new reviews, want one new review", name, err, len(f.asked))
		}
	}
	// The newest record decides, also when an older one passed.
	blocked := reviewpersona.Review{Persona: "qa-engineer", Findings: finding("HIGH", "drops data")}
	if err := recordPersonaReview(personaReviewRecord{Digest: digest, Review: blocked}); err != nil {
		t.Fatal(err)
	}
	if err := f.check("qa-engineer"); err == nil || !strings.Contains(err.Error(), "drops data") {
		t.Errorf("err = %v, want the newest record's block", err)
	}
}

func TestRecordedReviewDoesNotCountPastAnUnreadableLine(t *testing.T) {
	f := &fakeReviews{diff: "diff --git a/x b/x\n"}
	useFakeReviews(t, f)
	if err := f.check("qa-engineer"); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(auditLogDir(), personaReviewLog)
	appendLog := func(text string) {
		t.Helper()
		old, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(log, append(old, text...), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pass, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}

	// The cut-off line could be a later block, so the earlier pass is no proof.
	appendLog(string(pass[:len(pass)/2]) + "\n")
	for attempt := 1; attempt <= 2; attempt++ {
		if err := f.check("qa-engineer"); err != nil {
			t.Fatal(err)
		}
		if len(f.asked) != 2 {
			t.Fatalf("attempt %d: %d reviews, want one new review that then counts", attempt, len(f.asked))
		}
	}

	// A very long record must not hide the decision after it.
	appendLog(`{"digest":"` + strings.Repeat("x", 5<<20) + "\"}\n")
	var record personaReviewRecord
	if err := json.Unmarshal(pass, &record); err != nil {
		t.Fatal(err)
	}
	record.Review.Findings = finding("HIGH", "drops data")
	if err := recordPersonaReview(record); err != nil {
		t.Fatal(err)
	}
	if err := f.check("qa-engineer"); err == nil || !strings.Contains(err.Error(), "drops data") {
		t.Errorf("err = %v, want the block recorded last", err)
	}
}

func TestRecordedReviewDoesNotHideABrokenSetup(t *testing.T) {
	f := &fakeReviews{diff: "diff --git a/x b/x\n"}
	useFakeReviews(t, f)
	if err := f.check("qa-engineer"); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	personas := []string{"qa-engineer"}
	if _, err := checkRequiredPersonas(canceled, 7, "owner/repo", personas, reviewedRevision, time.Now()); err == nil {
		t.Error("a canceled caller got a pass from the record")
	}
	newMergeReviewer = func() (personaReviewer, error) { return nil, errors.New("unknown backend") }
	if err := f.check("qa-engineer"); !errors.Is(err, errPersonaReviewIncomplete) {
		t.Errorf("err = %v, want the invalid backend setting reported", err)
	}
}

func TestPersonaReviewKeepsTheCallersCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	review := func(context.Context, reviewpersona.Persona, string, string) (reviewpersona.Review, error) {
		cancel()
		return reviewpersona.Review{}, errors.New("signal: killed")
	}
	_, err := runPersonaReview(ctx, review, reviewpersona.Persona{ID: "qa-engineer"}, 7, "diff")
	if !errors.Is(err, context.Canceled) || errors.Is(err, errPersonaReviewIncomplete) {
		t.Errorf("err = %v, want the caller's cancellation and not a broken review", err)
	}
}

func TestUnrecordedReviewStopsTheMerge(t *testing.T) {
	f := &fakeReviews{diff: "diff --git a/x b/x\n"}
	useFakeReviews(t, f)
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SAFE_MERGE_AUDIT_DIR", blocked)
	if err := f.check("qa-engineer"); !errors.Is(err, errPersonaReviewIncomplete) {
		t.Errorf("err = %v, want one that stops watch mode", err)
	}
}

// gatedAt is pull request 7 as the gates before the personas saw it.
func gatedAt(head string) *gatedMerge {
	return &gatedMerge{state: PRState{BaseRefName: "main", HeadRefOid: head}}
}

func TestPersonaReviewIsPinnedToTheGatedRevision(t *testing.T) {
	f := &fakeReviews{diff: "diff --git a/x b/x\n"}
	useFakeReviews(t, f)
	cfg := MergeConfig{PRNumber: 7, Repo: "owner/repo", config: &Config{RequiredPersonas: []string{"qa-engineer"}}}
	gated := gatedAt(freshnessHeadOID)
	for _, want := range []bool{true, false} { // the second time it is on record
		if asked, err := checkPersonaGate(t.Context(), cfg, time.Now(), gated); err != nil || asked != want || gated.reviewed[7] != reviewedRevision {
			t.Fatalf("asked = %t, reviewed = %+v, err = %v, want %t and %+v", asked, gated.reviewed, err, want, reviewedRevision)
		}
	}
	if err := gated.confirmReviewed(7, reviewedRevision); err != nil {
		t.Errorf("an unchanged pull request was refused: %v", err)
	}
	if err := gated.confirmReviewed(6, reviewedRevision); !errors.Is(err, ErrPersonaGate) {
		t.Errorf("err = %v, want a refusal of a pull request that nobody reviewed", err)
	}
	if err := gated.confirmReviewed(6, liveBaseSnapshot{}); !errors.Is(err, ErrPersonaGate) {
		t.Errorf("a pull request nobody reviewed, with nothing known about it: err = %v", err)
	}
	for name, final := range map[string]liveBaseSnapshot{
		"head moved": {Branch: "main", OID: freshnessBaseOID, HeadOID: freshnessOldBaseOID},
		"base moved": {Branch: "main", OID: freshnessOldBaseOID, HeadOID: freshnessHeadOID},
		"retargeted": {Branch: "release", OID: freshnessBaseOID, HeadOID: freshnessHeadOID},
	} {
		if err := gated.confirmReviewed(7, final); !errors.Is(err, ErrPersonaGate) {
			t.Errorf("%s: err = %v, want a refusal", name, err)
		}
	}

	f.asked = nil
	t.Setenv("PERSONA_HEAD", freshnessOldBaseOID)
	if _, err := checkPersonaGate(t.Context(), cfg, time.Now(), gatedAt(freshnessHeadOID)); err == nil || len(f.asked) != 0 {
		t.Errorf("err = %v after %d reviews, want a refusal before any review of a head no gate checked", err, len(f.asked))
	}
}

func TestWatchStopsWhenAPersonaReviewDoesNotRun(t *testing.T) {
	attempts := 0
	err := watchMergeWithAttempt(context.Background(),
		MergeConfig{PRNumber: 7, Repo: "owner/repo", WatchTimeout: time.Minute, WatchInterval: time.Millisecond},
		func(context.Context, MergeConfig) error {
			attempts++
			return fmt.Errorf("required-persona gate: %w", errPersonaReviewIncomplete)
		})
	if attempts != 1 || !errors.Is(err, errPersonaReviewIncomplete) {
		t.Errorf("attempts = %d, err = %v, want one attempt that surfaces the failure", attempts, err)
	}
}

func TestRequiredPersonasRefuseAnEmptyDiff(t *testing.T) {
	f := &fakeReviews{diff: "\n"}
	useFakeReviews(t, f)
	if err := f.check("security-engineer"); err == nil || len(f.asked) != 0 {
		t.Errorf("err = %v after %d reviews, want a refusal before any review", err, len(f.asked))
	}
}

func TestParseConfigRequiredPersonas(t *testing.T) {
	cfg, err := ParseConfig([]byte("required_personas: [security-engineer, qa-engineer]\n"))
	if err != nil || len(cfg.RequiredPersonas) != 2 || cfg.IsEmpty() {
		t.Fatalf("cfg = %+v, err = %v", cfg, err)
	}
	for ids, want := range map[string]string{
		"gemini":                   "not in the registry",
		"product-manager":          "cannot block",
		"qa-engineer, qa-engineer": "listed twice",
		"null":                     "no persona ID",
		"qa-engineer, null":        "no persona ID",
		"~, qa-engineer":           "no persona ID",
	} {
		if _, err := ParseConfig([]byte("required_personas: [" + ids + "]\n")); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", ids, err, want)
		}
	}
}

// TestRequiredPersonasThroughAYAMLAlias pins that a list written once and
// referred to is read like any other, so an empty entry in it is refused too.
func TestRequiredPersonasThroughAYAMLAlias(t *testing.T) {
	const doc = "approval_policy:\n  human_required:\n    - {name: a, reason: r, patterns: &ids [%s]}\nrequired_personas: *ids\n"
	cfg, err := ParseConfig(fmt.Appendf(nil, doc, "qa-engineer"))
	if err != nil || len(cfg.RequiredPersonas) != 1 {
		t.Errorf("cfg = %+v, err = %v, want one persona", cfg, err)
	}
	if _, err := ParseConfig(fmt.Appendf(nil, doc, "qa-engineer, null")); err == nil || !strings.Contains(err.Error(), "no persona ID") {
		t.Errorf("err = %v, want the empty entry refused", err)
	}
}

// TestPersonaGateIsOffByDefault pins that a repository which lists no
// personas never reads a diff or reaches a model.
func TestPersonaGateIsOffByDefault(t *testing.T) {
	f := &fakeReviews{diff: "diff --git a/x b/x\n"}
	useFakeReviews(t, f)
	for _, cfg := range []*Config{nil, {}} {
		gated := gatedAt(freshnessHeadOID)
		asked, err := checkPersonaGate(t.Context(), MergeConfig{PRNumber: 7, Repo: "owner/repo", config: cfg}, time.Now(), gated)
		if err != nil || asked || gated.confirmReviewed(7, liveBaseSnapshot{}) != nil {
			t.Fatalf("asked = %t, reviewed = %+v, err = %v, want nothing to happen", asked, gated.reviewed, err)
		}
	}
	if len(f.asked) != 0 {
		t.Errorf("asked %v without required personas", f.asked)
	}
}

// TestDryRunChecksEverythingAgainAfterAReview runs every gate against a fake
// GitHub that changes while the persona is reading.
func TestDryRunChecksEverythingAgainAfterAReview(t *testing.T) {
	const openThread = `{"id":"T1","isResolved":false,"path":"x"}`
	pushes := []string{strings.Repeat("4", 40), strings.Repeat("5", 40), strings.Repeat("6", 40)}
	cases := map[string]struct {
		changes     string // what changes, empty for nothing
		to          []string
		skipThreads bool
		reviews     int
		want        string // empty means every gate passes
		personaGate bool   // the merge loop knows a persona refusal by its marker
	}{
		"nothing changes":              {reviews: 1},
		"a thread opens":               {changes: "THREADS", to: []string{openThread}, reviews: 1, want: "review-thread gate"},
		"a thread opens, gate skipped": {changes: "THREADS", to: []string{openThread}, skipThreads: true, reviews: 1},
		// The diff that was read is still the diff that would merge.
		"base moves":            {changes: "BASE", to: []string{freshnessOldBaseOID}, reviews: 1},
		"a push during review":  {changes: "HEAD", to: pushes[:1], reviews: 2},
		"a push at each review": {changes: "HEAD", to: pushes, reviews: 3, want: "kept changing", personaGate: true},
		// After the last persona gate, so only the freshness proof can see it.
		"base moves at the end": {changes: "LATE_BASE", to: []string{freshnessOldBaseOID}, reviews: 1, want: "changed after the review", personaGate: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			live := t.TempDir()
			t.Setenv("LIVE", live)
			t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
			set := func(key, value string) {
				if err := os.WriteFile(filepath.Join(live, key), []byte(value), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			set("BASE", freshnessBaseOID)
			set("HEAD", freshnessHeadOID)
			set("THREADS", "")
			set("READS", "")
			installRequiredCheckFakeGH(t, `
base=$(cat "$LIVE/BASE"); head=$(cat "$LIVE/HEAD")
case "$*" in
  *"--json number,title,url,state"*)
    printf '{"number":7,"state":"OPEN","mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","baseRefName":"main","headRefName":"topic","headRefOid":"%s","headRepository":{"name":"repo"},"headRepositoryOwner":{"login":"owner"}}' "$head" ;;
  *"--json baseRefName") printf '{"baseRefName":"main"}' ;;
  *rules/branches/main*) printf '[[]]' ;;
  *protection/required_status_checks*) printf 'gh: Branch not protected (HTTP 404)' >&2; exit 1 ;;
  "pr checks 7 "*) printf '[]' ;;
  *"--json headRefOid,commits") printf '{"headRefOid":"%s","commits":[{"committedDate":"2000-01-01T00:00:00Z"}]}' "$head" ;;
  *"--json baseRefName,headRefOid") printf '{"baseRefName":"main","headRefOid":"%s"}' "$head" ;;
  *git/ref/heads*)
    # Both persona gates have read the base twice by now.
    printf x >> "$LIVE/READS"
    if [ -f "$LIVE/LATE_BASE" ] && [ "$(wc -c < "$LIVE/READS")" -gt 2 ]; then base=$(cat "$LIVE/LATE_BASE"); fi
    printf '{"ref":"refs/heads/main","object":{"sha":"%s","type":"commit"}}' "$base" ;;
  *vnd.github.diff*) printf 'diff --git a/x b/x\n+%s\n' "$head" ;;
  "api graphql "*reviewThreads*) printf '{"data":{"repository":{"pullRequest":{"reviewThreads":{"nodes":[%s]}}}}}' "$(cat "$LIVE/THREADS")" ;;
  *compare/*)
    # macOS sh strips a prefix from each positional argument separately.
    request="$*"
    base=${request##*compare/}; base=${base%%...*}
    printf '{"status":"ahead","base_commit":{"sha":"%s"},"merge_base_commit":{"sha":"%s"}}' "$base" "$base" ;;
  "api repos/owner/repo/pulls/7") printf '{"number":7,"stack":null}' ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
			original := newMergeReviewer
			t.Cleanup(func() { newMergeReviewer = original })
			reviews := 0
			newMergeReviewer = func() (personaReviewer, error) {
				return func(_ context.Context, p reviewpersona.Persona, _, _ string) (reviewpersona.Review, error) {
					if reviews < len(tc.to) {
						set(tc.changes, tc.to[reviews])
					}
					reviews++
					return reviewpersona.Review{Persona: p.ID, Summary: "fine"}, nil
				}, nil
			}
			err := attemptMerge(t.Context(), MergeConfig{
				PRNumber: 7, Repo: "owner/repo", DryRun: true, SkipReviewCheck: tc.skipThreads,
				config: &Config{RequiredPersonas: []string{"qa-engineer"}},
				Now:    time.Date(2026, 9, 13, 0, 0, 0, 0, time.UTC),
			})
			if reviews != tc.reviews {
				t.Fatalf("%d reviews, want %d (err = %v)", reviews, tc.reviews, err)
			}
			if tc.want == "" {
				if err != nil {
					t.Errorf("a stable pull request was refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to contain %q", err, tc.want)
			}
			if !errors.Is(err, ErrMergeNotRequested) {
				t.Errorf("err = %v, want it marked as stopped before the merge request", err)
			}
			if got := errors.Is(err, ErrPersonaGate); got != tc.personaGate {
				t.Errorf("marked as a persona refusal = %t, want %t (err = %v)", got, tc.personaGate, err)
			}
		})
	}
}

// SAFEGIT-58: a stack merge lands every open pull request below the requested
// one, so the personas have to read each of them, and what changes in the stack
// meanwhile has to pass the gates too.
func TestStackMergeReviewsEveryPullRequestItLands(t *testing.T) {
	const diffCall = "api -H Accept: application/vnd.github.diff repos/o/r/compare/"
	withDiffs := func() map[string]string {
		replies := stackReplies()
		replies[diffCall+cloudBase+"..."+lowerHead] = "diff of 6\n"
		replies[diffCall+lowerHead+"..."+cloudHead] = "diff of 7\n"
		return replies
	}
	edited := func(call, from, to string) map[string]string {
		replies := withDiffs()
		if !strings.Contains(replies[call], from) {
			t.Fatalf("no %s in the reply to %s", from, call)
		}
		replies[call] = strings.Replace(replies[call], from, to, 1)
		return replies
	}
	const newBase = "4444444444444444444444444444444444444444"
	mainMoved := edited(callBaseRef, cloudBase, newBase)
	mainMoved["api repos/o/r/compare/"+newBase+"..."+lowerHead] = strings.ReplaceAll(mainMoved[callLowerCmp], cloudBase, newBase)
	for _, tc := range []struct {
		name   string
		bad    string            // the diff with a finding that must be fixed
		during map[string]string // what GitHub answers from the first review on
		late   map[string]string // what it answers after the last persona gate
		want   string            // empty when the stack may merge
	}{
		{name: "both are fine"},
		{name: "a finding on top", bad: "diff of 7\n", want: "required-persona gate: PR #7"},
		{name: "a finding below", bad: "diff of 6\n", want: "required-persona gate: PR #6"},
		{name: "one below becomes a draft", during: edited(callLowerPull, `"draft":false`, `"draft":true`), want: "PR #6 below it: state gate"},
		{name: "another one joins below", during: edited(callStack, `"state":"closed","merged_at":"2026-01-01T00:00:00Z"`, `"state":"open","merged_at":null`), want: "PR #5 below it: state gate"},
		{name: "main moves at the end", late: mainMoved, want: "PR #6 below it: required-persona gate: PR #6 changed after the review"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
			cloudGH(t, withDiffs())
			var read []string
			original := newMergeReviewer
			t.Cleanup(func() { newMergeReviewer = original })
			gates := 0
			newMergeReviewer = func() (personaReviewer, error) {
				if gates++; gates == 4 && tc.late != nil { // both diffs, twice
					cloudGH(t, tc.late)
				}
				return func(_ context.Context, p reviewpersona.Persona, _, content string) (reviewpersona.Review, error) {
					if tc.during != nil && len(read) == 0 {
						cloudGH(t, tc.during)
					}
					read = append(read, content)
					review := reviewpersona.Review{Persona: p.ID, Summary: "read it"}
					if content == tc.bad {
						review.Findings = finding("HIGH", "drops data")
					}
					return review, nil
				}, nil
			}
			err := attemptMerge(t.Context(), MergeConfig{
				PRNumber: 7, Repo: "o/r", DryRun: true, Stack: true,
				config: &Config{RequiredPersonas: []string{"qa-engineer"}},
			})
			if tc.want == "" && (err != nil || !slices.Equal(read, []string{"diff of 6\n", "diff of 7\n"})) {
				t.Errorf("read %q, err = %v, want both diffs and no refusal", read, err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

// A crash can leave half a record without its newline. The next review must not
// be written onto that line, where it would be lost and asked for again.
func TestPersonaReviewAfterTruncatedLog(t *testing.T) {
	f := &fakeReviews{diff: "diff --git a/x b/x\n+one\n"}
	useFakeReviews(t, f)
	if err := os.WriteFile(filepath.Join(auditLogDir(), personaReviewLog), []byte(`{"timestamp":"cut`), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := f.check("qa-engineer"); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.asked) != 1 {
		t.Fatalf("paid for %d reviews of the same diff", len(f.asked))
	}
}
