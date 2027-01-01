package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/internal/mergeloop"
	"github.com/vbonnet/dear-agent/internal/safegit"
)

// The same feature is applied before and after a change on main. Its own
// diff against main is identical, but merging the new head into release
// would also bring in the unreviewed main-only file.
func TestReviewCoverageUsesPullRequestBase(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git := func(args ...string) string {
		t.Helper()
		return strings.TrimSpace(gittest.Run(t, dir, args...))
	}
	add := func(name string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", name)
		git("commit", "-qm", name)
		return git("rev-parse", "HEAD")
	}
	git("init", "-q", "-b", "main")
	release := add("base")
	git("branch", "release", release)
	main := add("main-only")
	git("switch", "-qc", "first", release)
	first := add("feature")
	git("switch", "-qc", "second", main)
	second := add("feature")
	git("switch", "-q", "main")
	t.Setenv("FIXTURE", dir)
	for _, tc := range []struct {
		name    string
		covered bool
	}{
		{"main", true},
		{"release", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serve := func(name string, value any) {
				t.Helper()
				data, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				t.Setenv(name, string(data))
			}
			t.Setenv("DEFAULT_BRANCH", tc.name)
			serve("PULLS", []any{map[string]any{"number": 7, "author": map[string]string{"login": "owner"}, "headRefOid": second,
				"baseRefName": tc.name}})
			serve("COMMENTS", [][]ghPost{{codexSays(first)}})
			serve("REVIEWS", [][]ghPost{{geminiSays("owner", first, geminiCleanLine)}})
			installMergeLoopFakeGH(t, `
for last; do :; done
case "$*" in
  "pr list"*) printf '%s\n' "$PULLS" ;;
  *repos/owner/repo/issues/7/comments*) printf '%s\n' "$COMMENTS" ;;
  *repos/owner/repo/issues/7/events*) echo '[[]]' ;;
  *repos/owner/repo/pulls/7/reviews*) printf '%s\n' "$REVIEWS" ;;
  *repos/owner/repo/git/ref/*) git -C "$FIXTURE" rev-parse "$DEFAULT_BRANCH" ;;
  *repos/owner/repo/compare/*) git -C "$FIXTURE" diff "${last##*/compare/}" ;;
  *) exit 2 ;;
esac`)
			lister := &ghLister{files: noChangedFiles, project: func(context.Context, int, string) ([]safegit.RequiredCheck, error) { return nil, nil }}
			prs, err := lister.ListOpen(t.Context(), "owner/repo", 10)
			if err != nil || len(prs) != 1 {
				t.Fatalf("listing PR: %v, %v", prs, err)
			}
			missing, err := (ghReviewGate{}).MissingReviews(t.Context(), "owner/repo", prs[0])
			if err != nil {
				t.Fatal(err)
			}
			if tc.covered && len(missing) != 0 || !tc.covered && strings.Join(missing, ",") != "Codex,Gemini" {
				t.Fatalf("reviewers missing %v, want covered=%v", missing, tc.covered)
			}
		})
	}

	// The head deletes main-only. Across a fast-forward the two
	// branch-name queries each show only the added feature.
	git("switch", "-q", "second")
	git("rm", "main-only")
	git("commit", "-qm", "remove")
	head := git("rev-parse", "HEAD")
	t.Setenv("OLD", release)
	t.Setenv("TIP", main)
	t.Setenv("HEAD_SHA", head)
	installMergeLoopFakeGH(t, `
for last; do :; done
case "$last" in
  */git/ref/heads%2Fmain) echo "$TIP" ;;
  */compare/main..."$HEAD_SHA") git -C "$FIXTURE" diff "$OLD...$HEAD_SHA" ;;
  */compare/*) git -C "$FIXTURE" diff "${last##*/compare/}" ;;
  *) exit 2 ;;
esac`)
	s := sameChange{repo: "owner/repo", base: "main", head: head}
	if ok, err := s.as(t.Context(), second); err != nil || ok {
		t.Fatalf("unreviewed deletion: covered=%t, error %v", ok, err)
	}
}

func TestIdenticalNonDiffs(t *testing.T) {
	t.Setenv("TIP", movedSHA)
	installMergeLoopFakeGH(t, `
case "$*" in
  *git/ref/*) echo "$TIP" ;;
  *compare/*) echo '{}' ;;
  *) exit 2 ;;
esac`)
	s := sameChange{repo: "owner/repo", base: "main", head: updatedSHA}
	if ok, err := s.as(t.Context(), reviewedSHA); ok || err != nil {
		t.Fatalf("two JSON replies: covered=%t, error %v", ok, err)
	}
}

// Anything but one full commit id stops the check before it compares. A tag or
// a missing type leaves the answer empty, because the query asks for a commit.
func TestTargetBranchMustBeOneCommit(t *testing.T) {
	compared := filepath.Join(t.TempDir(), "compared")
	t.Setenv("COMPARED", compared)
	installMergeLoopFakeGH(t, `
case "$*" in
  *'select(.type == "commit")'*git/ref/*) printf '%s' "$TIP" ;;
  *compare/*) : > "$COMPARED"; echo 'diff --git a/x b/x' ;;
  *) echo "unexpected: $*" >&2; exit 2 ;;
esac`)
	for name, tip := range map[string]string{
		"no commit":     "",
		"short":         movedSHA[:12],
		"too long":      movedSHA + "0",
		"not hex":       "g" + movedSHA[1:],
		"two commits":   movedSHA + "\n" + updatedSHA,
		"error message": "Not Found",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TIP", tip)
			s := sameChange{repo: "owner/repo", base: "main", head: updatedSHA}
			ok, err := s.as(t.Context(), reviewedSHA)
			if ok || err == nil || !strings.Contains(err.Error(), "invalid target branch commit") {
				t.Errorf("covered=%t, error %v", ok, err)
			}
			if _, err := os.Stat(compared); !os.IsNotExist(err) {
				t.Errorf("compared against %q", tip)
			}
		})
	}
}

func TestMergeRefusesRetargetAfterReview(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	t.Setenv("LIVE_HEAD", reviewedSHA)
	installMergeLoopFakeGH(t, `
case "$*" in
  "pr view 7 "*) printf '{"number":7,"state":"OPEN","baseRefName":"release","headRefOid":"%s","headRefName":"topic","mergeable":"MERGEABLE","mergeStateStatus":"CLEAN"}\n' "$LIVE_HEAD" ;;
  *) exit 2 ;;
esac`)
	merger := &safeMerger{dryRun: true}
	pr := mergeloop.PR{Number: 7, BaseRefName: "main", HeadSHA: reviewedSHA}
	err := merger.Merge(t.Context(), "owner/repo", pr)
	if !errors.Is(err, safegit.ErrMergeNotRequested) || !strings.Contains(err.Error(), "main to release") {
		t.Fatalf("expected refusal for the change from main to release, got %v", err)
	}
	pr.BaseRefName = ""
	if err := merger.Merge(t.Context(), "owner/repo", pr); !errors.Is(err, mergeloop.ErrMergeNotStarted) {
		t.Fatalf("missing classified target: %v", err)
	}
}
