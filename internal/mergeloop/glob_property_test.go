package mergeloop

import (
	"regexp"
	"strings"
	"testing"

	"github.com/leanovate/gopter"
	"github.com/leanovate/gopter/gen"
	"github.com/leanovate/gopter/prop"
)

// referenceGlob is an independent statement of the glob semantics, built by
// translating the pattern to a regular expression. It shares no code with
// matchGlob, so agreement between the two is evidence, not tautology.
func referenceGlob(pattern, path string) bool {
	var segs []string
	for s := range strings.SplitSeq(pattern, "/") {
		if s == "**" && len(segs) > 0 && segs[len(segs)-1] == "**" {
			continue // consecutive "**" mean the same as one
		}
		segs = append(segs, s)
	}
	var b strings.Builder
	b.WriteString("^")
	for i, s := range segs {
		last := i == len(segs)-1
		if s == "**" {
			switch {
			case last && i == 0:
				b.WriteString(".*")
			case last:
				b.WriteString("(?:/.*)?")
			case i == 0:
				b.WriteString("(?:[^/]*/)*")
			default:
				b.WriteString("/(?:[^/]*/)*")
			}
			continue
		}
		if i > 0 && segs[i-1] != "**" {
			b.WriteString("/")
		}
		for j, part := range strings.Split(s, "*") {
			if j > 0 {
				b.WriteString("[^/]*")
			}
			b.WriteString(regexp.QuoteMeta(part))
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String()).MatchString(path)
}

func globSegmentGen() gopter.Gen {
	return gen.OneConstOf("a", "b", "ab", "*", "a*", "*b", "a*b", "**", "")
}

func pathSegmentGen() gopter.Gen {
	return gen.OneConstOf("a", "b", "ab", "ba", "aab", "")
}

func joinGen(n int, seg gopter.Gen) gopter.Gen {
	return gen.SliceOfN(n, seg).Map(func(v []string) string { return strings.Join(v, "/") })
}

func TestMatchGlobAgreesWithReference(t *testing.T) {
	params := gopter.DefaultTestParameters()
	params.MinSuccessfulTests = 20000
	properties := gopter.NewProperties(params)
	properties.Property("matchGlob equals the regexp reference", prop.ForAll(
		func(pattern, path string) bool { return matchGlob(pattern, path) == referenceGlob(pattern, path) },
		gen.IntRange(1, 4).FlatMap(func(n any) gopter.Gen { return joinGen(n.(int), globSegmentGen()) }, nil),
		gen.IntRange(1, 5).FlatMap(func(n any) gopter.Gen { return joinGen(n.(int), pathSegmentGen()) }, nil),
	))
	properties.TestingRun(t)
}

// Every real carve-out glob must also agree with the reference on paths
// drawn from the carve-out categories.
func TestDefaultSensitiveGlobsAgreeWithReference(t *testing.T) {
	for _, g := range DefaultSensitiveGlobs {
		for _, p := range carveOutSamplePaths {
			if got, want := matchGlob(g, p), referenceGlob(g, p); got != want {
				t.Errorf("matchGlob(%q, %q) = %v, reference says %v", g, p, got, want)
			}
		}
	}
}

var carveOutSamplePaths = []string{
	"AGENTS.md", "agm/AGENTS.md", "CLAUDE.md", "docs/policies/autonomous-merge.ai.md",
	".claude/settings.json", ".github/rulesets/main.json", "infra/main.tf", "infra",
	"internal/auth/token.go", "internal/oauth/token.go", "internal/mergeloop/classify.go",
	"cmd/mergeloop/adapters.go", "cmd/safe-merge/main.go", "cmd/relocated/main.go",
	"agm/internal/gateway/ratelimiter.go", "agm/internal/gateway/ratelimiter_test.go",
	"pkg/llm/provider/budget_breaker.go", "deploy/launchd/com.dear-agent.mergeloop.plist",
	"verify/mergeloop/MergeLoop/Statements.lean", "README.md", "docs/USER_GUIDE.md",
	"internal/thing/file.go", "",
	// Paths the wider human-only list (PR #1616) carves out.
	".github/workflows/ci.yml", "CODEOWNERS", ".github/CODEOWNERS", ".safe-merge.yml",
	"deploy/manifest.yaml", "cmd/pretool-bash/main.go", "cmd/babysit-prs/main.go",
	"agm/internal/permissionparity/SPEC.md", "agm/internal/ops/cross_check.go",
	"cmd/pretoolx/main.go",
	// Review machinery and hooks, as listed in REVIEW.md §3.
	"REVIEW.md", "docs/REVIEW.md", "cmd/ai-review/main.go", ".codex/hooks.json",
	"scripts/git-hooks/post-merge", "engram/hooks/builtin/cleanup.go",
	"action.yml", "action.yaml", "tools/deploy/action.yml", "tools/deploy/action.yaml",
	"agm/internal/rbac/profiles.go",
}

// carveOutClear is the condition MLP-20 requires of every green PR, computed
// without calling Classify or matchGlob.
func carveOutClear(p Policy, pr PR) bool {
	if pr.IsDraft || pr.ChangedFilesTruncated || pr.ChangedFilesError != "" ||
		pr.ReviewDecision == "CHANGES_REQUESTED" {
		return false
	}
	for _, l := range p.BlockLabels {
		for _, have := range pr.Labels {
			if strings.EqualFold(l, have) {
				return false
			}
		}
	}
	for _, f := range pr.ChangedFiles {
		for _, g := range p.SensitiveGlobs {
			if referenceGlob(g, f) {
				return false
			}
		}
	}
	return true
}

func pick[T any](options []T, n int) T { return options[n%len(options)] }

// prFromSeeds builds a pull request from random integers, so gopter can
// explore every combination of the fields that classification reads.
func prFromSeeds(s []int) PR {
	labels := []string{"needs-security-review", "NEEDS-HUMAN", "do-not-merge", "abandoned", "enhancement", "Blocked"}
	verdicts := []CheckVerdict{CheckPass, CheckPending, CheckFail}
	pr := PR{
		Number:           1,
		IsDraft:          s[0]%5 == 0,
		Mergeable:        pick([]string{"MERGEABLE", "MERGEABLE", "CONFLICTING", "UNKNOWN"}, s[1]),
		MergeStateStatus: pick([]string{"CLEAN", "CLEAN", "BLOCKED", "BEHIND", "DIRTY", "DRAFT", "UNKNOWN"}, s[2]),
		ReviewDecision:   pick([]string{"", "", "APPROVED", "CHANGES_REQUESTED"}, s[3]),
		Checks: []Check{
			{Name: "Build", Verdict: pick(verdicts, s[4]), Required: true},
			{Name: "Advisory", Verdict: pick(verdicts, s[5]), Required: s[5]%2 == 0},
		},
		CheckProjectionError:  pick([]string{"", "", "", "timeout"}, s[6]),
		ChangedFilesTruncated: s[7]%7 == 0,
		ChangedFilesError:     pick([]string{"", "", "", "", "HTTP 502"}, s[8]),
	}
	for i := range s[9] % 3 {
		pr.Labels = append(pr.Labels, pick(labels, s[10]+i))
	}
	for i := range s[11] % 4 {
		pr.ChangedFiles = append(pr.ChangedFiles, pick(carveOutSamplePaths, s[12]+7*i))
	}
	return pr
}

// MLP-20: no pull request that meets a carve-out condition classifies green.
func TestClassifyGreenImpliesCarveOutClear(t *testing.T) {
	params := gopter.DefaultTestParameters()
	params.MinSuccessfulTests = 20000
	properties := gopter.NewProperties(params)
	policy := NewPolicy()
	properties.Property("green implies carve-out clear", prop.ForAll(
		func(seeds []int) bool {
			pr := prFromSeeds(seeds)
			attempts, agentActive := seeds[13]%4, seeds[13]%5 == 0
			if policy.Classify(pr, attempts, agentActive).State != StateGreen {
				return true
			}
			return carveOutClear(policy, pr)
		},
		gen.SliceOfN(14, gen.IntRange(0, 1<<20)),
	))
	properties.TestingRun(t)
}
