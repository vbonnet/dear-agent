package safegit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	return checkRequiredPersonas(context.Background(), 7, "owner/repo", ids, reviewedRevision, time.Now())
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
	if err := checkRequiredPersonas(canceled, 7, "owner/repo", personas, reviewedRevision, time.Now()); err == nil {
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

func TestPersonaReviewIsPinnedToTheGatedRevision(t *testing.T) {
	f := &fakeReviews{diff: "diff --git a/x b/x\n"}
	useFakeReviews(t, f)
	cfg := MergeConfig{PRNumber: 7, Repo: "owner/repo", config: &Config{RequiredPersonas: []string{"qa-engineer"}}}
	reviewed, err := requirePersonaReviews(t.Context(), cfg, "main", freshnessHeadOID, time.Now())
	if err != nil || reviewed == nil || *reviewed != reviewedRevision {
		t.Fatalf("reviewed = %+v, err = %v, want %+v", reviewed, err, reviewedRevision)
	}
	if err := confirmPersonaRevision(cfg, reviewed, reviewedRevision); err != nil {
		t.Errorf("an unchanged pull request was refused: %v", err)
	}
	for name, final := range map[string]liveBaseSnapshot{
		"head moved": {Branch: "main", OID: freshnessBaseOID, HeadOID: freshnessOldBaseOID},
		"base moved": {Branch: "main", OID: freshnessOldBaseOID, HeadOID: freshnessHeadOID},
		"retargeted": {Branch: "release", OID: freshnessBaseOID, HeadOID: freshnessHeadOID},
	} {
		if err := confirmPersonaRevision(cfg, reviewed, final); !errors.Is(err, ErrPersonaGate) {
			t.Errorf("%s: err = %v, want a refusal", name, err)
		}
	}

	f.asked = nil
	t.Setenv("PERSONA_HEAD", freshnessOldBaseOID)
	if _, err := requirePersonaReviews(t.Context(), cfg, "main", freshnessHeadOID, time.Now()); err == nil || len(f.asked) != 0 {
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
	} {
		if _, err := ParseConfig([]byte("required_personas: [" + ids + "]\n")); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", ids, err, want)
		}
	}
}

// TestRequirePersonaReviewsIsOffByDefault pins that a repository which lists no
// personas never reads a diff or reaches a model.
func TestRequirePersonaReviewsIsOffByDefault(t *testing.T) {
	f := &fakeReviews{diff: "diff --git a/x b/x\n"}
	useFakeReviews(t, f)
	for _, cfg := range []*Config{nil, {}} {
		reviewed, err := requirePersonaReviews(t.Context(), MergeConfig{PRNumber: 7, Repo: "owner/repo", config: cfg}, "main", freshnessHeadOID, time.Now())
		if err != nil || reviewed != nil {
			t.Fatalf("reviewed = %+v, err = %v, want nothing to happen", reviewed, err)
		}
	}
	if len(f.asked) != 0 {
		t.Errorf("asked %v without required personas", f.asked)
	}
}

// TestDryRunRefusesAPullRequestThatChangedDuringTheReview runs every gate
// against a fake GitHub that changes while the persona is reading.
func TestDryRunRefusesAPullRequestThatChangedDuringTheReview(t *testing.T) {
	const openThread = `{"id":"T1","isResolved":false,"path":"x"}`
	cases := map[string]struct {
		changes     string // what changes, empty for nothing
		to          string
		skipThreads bool
		want        string // empty means every gate passes
	}{
		"nothing changes":              {},
		"base moves":                   {changes: "BASE", to: freshnessOldBaseOID, want: "changed during the review"},
		"head moves":                   {changes: "HEAD", to: freshnessOldBaseOID, want: "head changed"},
		"a thread opens":               {changes: "THREADS", to: openThread, want: "review-thread gate"},
		"a thread opens, gate skipped": {changes: "THREADS", to: openThread, skipThreads: true},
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
  *git/ref/heads*) printf '{"ref":"refs/heads/main","object":{"sha":"%s","type":"commit"}}' "$base" ;;
  *vnd.github.diff*) printf 'diff --git a/x b/x\n' ;;
  "api graphql "*reviewThreads*) printf '{"data":{"repository":{"pullRequest":{"reviewThreads":{"nodes":[%s]}}}}}' "$(cat "$LIVE/THREADS")" ;;
  *compare/*) printf '{"status":"ahead","base_commit":{"sha":"%s"},"merge_base_commit":{"sha":"%s"}}' "$base" "$base" ;;
  "api repos/owner/repo/pulls/7") printf '{"number":7,"stack":null}' ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
			original := newMergeReviewer
			t.Cleanup(func() { newMergeReviewer = original })
			reviews := 0
			newMergeReviewer = func() (personaReviewer, error) {
				return func(_ context.Context, p reviewpersona.Persona, _, _ string) (reviewpersona.Review, error) {
					reviews++
					if tc.changes != "" {
						set(tc.changes, tc.to)
					}
					return reviewpersona.Review{Persona: p.ID, Summary: "fine"}, nil
				}, nil
			}
			err := attemptMerge(t.Context(), MergeConfig{
				PRNumber: 7, Repo: "owner/repo", DryRun: true, SkipReviewCheck: tc.skipThreads,
				config: &Config{RequiredPersonas: []string{"qa-engineer"}},
				Now:    time.Date(2026, 9, 13, 0, 0, 0, 0, time.UTC),
			})
			if reviews != 1 {
				t.Fatalf("%d reviews, want 1 (err = %v)", reviews, err)
			}
			if tc.want == "" {
				if err != nil {
					t.Errorf("a stable pull request was refused: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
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
