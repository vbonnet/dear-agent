package safegit

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fakeGH struct {
	view     string
	viewErr  error
	graphErr error
	calls    [][]string
}

func (f *fakeGH) run(_ context.Context, args ...string) ([]byte, error) {
	f.calls = append(f.calls, args)
	if len(args) > 1 && args[1] == "graphql" {
		return []byte(`{"data":{"updatePullRequestBranch":{"pullRequest":{"headRefOid":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}}`), f.graphErr
	}
	return []byte(f.view), f.viewErr
}

func (f *fakeGH) mutations() [][]string {
	var out [][]string
	for _, c := range f.calls {
		if len(c) > 1 && c[1] == "graphql" {
			out = append(out, c)
		}
	}
	return out
}

const rebasablePRJSON = `{"node_id":"PR_x","state":"open",
 "head":{"ref":"fix/thing","sha":"abc1234def","repo":{"full_name":"vbonnet/dear-agent"}},
 "base":{"ref":"main","repo":{"default_branch":"main"}}}`

// SAFE-REBASE-06: the rebase is requested on GitHub with the head SHA that was
// read, so a concurrent push makes GitHub refuse it.
func TestSafeRebasePR_RebasesWithExpectedHead(t *testing.T) {
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	gh := &fakeGH{view: rebasablePRJSON}
	res, err := SafeRebasePR(context.Background(), PRRebaseConfig{Repo: "vbonnet/dear-agent", PR: 7}, gh.run)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.ResultHead != strings.Repeat("a", 40) || !res.Updated || res.HeadRef != "fix/thing" || res.BaseRef != "main" {
		t.Fatalf("result = %+v", res)
	}
	m := gh.mutations()
	if len(m) != 1 {
		t.Fatalf("want exactly one rebase mutation, got %d", len(m))
	}
	joined := strings.Join(m[0], " ")
	for _, want := range []string{"expectedHeadOid:$sha", "updateMethod:REBASE", "pr=PR_x", "sha=abc1234def"} {
		if !strings.Contains(joined, want) {
			t.Errorf("mutation call missing %q: %s", want, joined)
		}
	}
	if got := strings.Join(gh.calls[0], " "); got != "api repos/vbonnet/dear-agent/pulls/7" {
		t.Errorf("view call = %q", got)
	}
}

// SAFE-REBASE-07: refused PRs are never mutated.
func TestSafeRebasePR_RefusesUnsafePRs(t *testing.T) {
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	cases := map[string]string{
		"closed":    strings.Replace(rebasablePRJSON, `"open"`, `"closed"`, 1),
		"fork":      strings.Replace(rebasablePRJSON, `"vbonnet/dear-agent"`, `"someone/dear-agent"`, 1),
		"no repo":   strings.Replace(rebasablePRJSON, `"repo":{"full_name":"vbonnet/dear-agent"}`, `"repo":null`, 1),
		"protected": strings.Replace(rebasablePRJSON, `"ref":"fix/thing"`, `"ref":"master"`, 1),
		"head=base": strings.Replace(rebasablePRJSON, `"ref":"fix/thing"`, `"ref":"main"`, 1),
		"no sha":    strings.Replace(rebasablePRJSON, `"abc1234def"`, `""`, 1),
		// A repository whose default is trunk: a PR from trunk into a release
		// branch must not have trunk rewritten.
		"default head": strings.NewReplacer(`"ref":"fix/thing"`, `"ref":"trunk"`, `"ref":"main"`, `"ref":"release/1.0"`,
			`"default_branch":"main"`, `"default_branch":"trunk"`).Replace(rebasablePRJSON),
		"unknown default": strings.Replace(rebasablePRJSON, `"repo":{"default_branch":"main"}`, `"repo":null`, 1),
	}
	for name, view := range cases {
		t.Run(name, func(t *testing.T) {
			gh := &fakeGH{view: view}
			if _, err := SafeRebasePR(context.Background(), PRRebaseConfig{Repo: "vbonnet/dear-agent", PR: 7}, gh.run); err == nil {
				t.Fatal("want a refusal")
			}
			if len(gh.mutations()) != 0 {
				t.Fatal("a refused PR must not be rebased")
			}
		})
	}
}

func TestSafeRebasePR_ValidatesArguments(t *testing.T) {
	gh := &fakeGH{view: rebasablePRJSON}
	for _, cfg := range []PRRebaseConfig{
		{Repo: "dear-agent", PR: 7},
		{Repo: "a/b/c", PR: 7},
		{Repo: "vbonnet/dear-agent", PR: 0},
	} {
		if _, err := SafeRebasePR(context.Background(), cfg, gh.run); err == nil {
			t.Errorf("config %+v: want an argument error", cfg)
		}
	}
	if len(gh.calls) != 0 {
		t.Fatalf("invalid arguments must not reach gh, got %d calls", len(gh.calls))
	}
}

func TestSafeRebasePR_DryRunDoesNotMutate(t *testing.T) {
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	gh := &fakeGH{view: rebasablePRJSON}
	res, err := SafeRebasePR(context.Background(), PRRebaseConfig{Repo: "vbonnet/dear-agent", PR: 7, DryRun: true}, gh.run)
	if err != nil || res.Updated || len(gh.mutations()) != 0 {
		t.Fatalf("dry run: res=%+v err=%v mutations=%d", res, err, len(gh.mutations()))
	}
}

func TestSafeRebasePR_ReportsGitHubRefusal(t *testing.T) {
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	gh := &fakeGH{view: rebasablePRJSON, graphErr: errors.New("Head branch was modified")}
	res, err := SafeRebasePR(context.Background(), PRRebaseConfig{Repo: "vbonnet/dear-agent", PR: 7}, gh.run)
	if err == nil || res.Updated {
		t.Fatalf("want a refusal error and Updated=false, got res=%+v err=%v", res, err)
	}
	if len(gh.mutations()) != 1 {
		t.Fatalf("a refused rebase must not be retried, got %d attempts", len(gh.mutations()))
	}
}
