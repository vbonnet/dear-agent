package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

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
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "core.hooksPath=" + os.DevNull,
			"-c", "user.name=Fixture", "-c", "user.email=test@example.invalid"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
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
			serve("PULLS", []any{map[string]any{"number": 7, "author": map[string]string{"login": "owner"}, "headRefOid": second,
				"baseRefName": tc.name}})
			serve("COMMENTS", [][]ghPost{{codexSays(first)}})
			serve("REVIEWS", [][]ghPost{{geminiSays("owner", first, geminiCleanLine)}})
			installMergeLoopFakeGH(t, `
for last; do :; done
case "$*" in
  "pr list"*) printf '%s\n' "$PULLS" ;;
  *repos/owner/repo/issues/7/comments*) printf '%s\n' "$COMMENTS" ;;
  *repos/owner/repo/pulls/7/reviews*) printf '%s\n' "$REVIEWS" ;;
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
}
