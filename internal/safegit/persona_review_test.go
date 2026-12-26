package safegit

import (
	"context"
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
	f.setDiff(t, f.diff)
	installRequiredCheckFakeGH(t, `
case "$*" in
  "pr diff 7 --repo owner/repo") cat "$PERSONA_DIFF" ;;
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

func (f *fakeReviews) check(ids ...string) error {
	return checkRequiredPersonas(context.Background(), 7, "owner/repo", ids, time.Now())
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
	before := personaReviewDigest(p, []byte("diff"))
	p.Focus = "tests, but not for comments"
	if personaReviewDigest(p, []byte("diff")) == before {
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
				if !errors.Is(err, errPersonaReviewDidNotRun) || !strings.Contains(err.Error(), "security-engineer") {
					t.Fatalf("err = %v, want a review that did not run, naming the persona", err)
				}
			}
			if len(f.asked) != 2 {
				t.Errorf("a review that did not run was remembered as finished")
			}
		})
	}
}

func TestWatchStopsWhenAPersonaReviewDoesNotRun(t *testing.T) {
	attempts := 0
	err := watchMergeWithAttempt(context.Background(),
		MergeConfig{PRNumber: 7, Repo: "owner/repo", WatchTimeout: time.Minute, WatchInterval: time.Millisecond},
		func(context.Context, MergeConfig) error {
			attempts++
			return fmt.Errorf("required-persona gate: %w", errPersonaReviewDidNotRun)
		})
	if attempts != 1 || !errors.Is(err, errPersonaReviewDidNotRun) {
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
		if err := requirePersonaReviews(t.Context(), MergeConfig{PRNumber: 7, Repo: "owner/repo", config: cfg}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.asked) != 0 {
		t.Errorf("asked %v without required personas", f.asked)
	}
}
