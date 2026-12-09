package mergeloop

import (
	"fmt"
	"strings"
	"testing"
)

// Every carve-out category named by docs/policies/autonomous-merge.ai.md must
// actually block. A category declared in the policy but missing from
// DefaultSensitiveGlobs is not enforced at all: Classify returns StateGreen and
// hands the PR to safe-merge, so the human-only boundary exists only on paper.
func TestClassify_PolicyCarveOutsAreEnforced(t *testing.T) {
	tests := []struct {
		category string
		path     string
	}{
		{"money — billing", "internal/billing/invoice.go"},
		{"money — payments", "pkg/payments/charge.go"},
		{"money — budget", "agm/internal/budget/tracker.go"},
		{"money — quota parity", "agm/internal/quotaparity/compare.go"},
		{"money — rate limiter", "agm/internal/gateway/ratelimiter.go"},
		{"money — budget breaker", "pkg/llm/provider/budget_breaker.go"},

		{"security — auth", "internal/auth/token.go"},
		{"security — secrets", "internal/secrets/store.go"},

		{"infrastructure — terraform", "infra/main.tf"},
		{"infrastructure — rulesets", ".github/rulesets/main.json"},

		{"governance — root agent contract", "AGENTS.md"},
		{"governance — nested agent contract", "agm/AGENTS.md"},
		{"governance — claude contract", "CLAUDE.md"},
		{"governance — codex contract", "CODEX.md"},
		{"governance — gemini contract", "GEMINI.md"},
		{"governance — harness config", ".claude/settings.json"},
		{"governance — agent hooks", ".agents/hooks.json"},
		{"governance — policy documents", "docs/policies/autonomous-merge.ai.md"},

		{"control surface — merge classification", "internal/mergeloop/classify.go"},
		{"control surface — git guard", "internal/safegit/push.go"},
		{"control surface — filesystem guard", "internal/fsguard/bash.go"},
		{"control surface — safe-merge", "cmd/safe-merge/main.go"},
		{"control surface — safe-pr", "cmd/safe-pr/main.go"},
		{"control surface — safe-push", "cmd/safe-push/main.go"},
		{"control surface — alert router", "agm/internal/ops/alert_router.go"},
		{"control surface — completion watcher", "agm/internal/ops/completion_watcher.go"},

		{"control surface — CI workflow", ".github/workflows/ci.yml"},
		{"control surface — code owners", "CODEOWNERS"},
		{"control surface — safe-merge approval policy", ".safe-merge.yml"},
		{"control surface — deploy manifest", "deploy/manifest.yaml"},
		{"control surface — recovery-loop jobs", "deploy/recovery-loop/jobs.json"},
		{"control surface — absence-alarm pulses", "deploy/absence-alarm/pulses.json"},
		{"control surface — write guard command", "cmd/pretool-bash-write-guard/main.go"},
		{"control surface — token refresher", "cmd/token-refresher/main.go"},
		{"control surface — credential monitor", "cmd/credential-monitor/main.go"},
		{"control surface — babysit-prs", "cmd/babysit-prs/main.go"},
		{"control surface — pr-blockers", "cmd/pr-blockers/main.go"},
		{"control surface — merge audit", "cmd/merge-audit/main.go"},
		{"control surface — override ledger", "cmd/override-ledger-append/main.go"},
		{"control surface — review thread resolver", "cmd/resolve-review-threads/main.go"},
		{"control surface — permission parity", "agm/internal/permissionparity/SPEC.md"},
		{"control surface — supervisor auto-approve allowlist", "agm/internal/ops/cross_check.go"},
	}

	policy := NewPolicy()
	for _, tt := range tests {
		t.Run(tt.category, func(t *testing.T) {
			pr := PR{
				Number:           1,
				Mergeable:        "MERGEABLE",
				MergeStateStatus: "CLEAN",
				ChangedFiles:     []string{tt.path},
			}
			got := policy.Classify(pr, 0, false)
			if got.State != StateBlockedPolicy {
				t.Errorf("Classify(%s) = %v, want StateBlockedPolicy — this carve-out is declared in the policy but not enforced", tt.path, got.State)
			}
		})
	}
}

// The carve-outs must not swallow ordinary work, or agents lose the autonomy
// the policy is explicitly granting them.
func TestClassify_RoutinePathsAreNotCarvedOut(t *testing.T) {
	routine := []string{
		"README.md",
		"docs/adr/ADR-034-squash-only-merge-contract.md",
		"internal/speccoverage/speccoverage.go",
		"cmd/cleanup-worktrees/main.go",
		"agm/internal/tmux/tmux.go",
		"pkg/cihealth/escape.go",
	}

	policy := NewPolicy()
	for _, path := range routine {
		t.Run(path, func(t *testing.T) {
			pr := PR{
				Number:           2,
				Mergeable:        "MERGEABLE",
				MergeStateStatus: "CLEAN",
				ChangedFiles:     []string{path},
			}
			if got := policy.Classify(pr, 0, false); got.State == StateBlockedPolicy {
				t.Errorf("Classify(%s) = StateBlockedPolicy (%s) — routine work must stay agent-mergeable", path, got.Reason)
			}
		})
	}
}

// gh emits `files(first: 100)` for a pull request's file connection and never
// paginates it, so a governance or control-surface path beyond the cap is
// simply absent from ChangedFiles. Matching globs against a partial list would
// clear a PR nobody fully inspected, so classification fails closed instead.
func TestClassify_TruncatedChangedFilesFailsClosed(t *testing.T) {
	policy := NewPolicy()
	pr := PR{
		Number:                1,
		Mergeable:             "MERGEABLE",
		MergeStateStatus:      "CLEAN",
		ChangedFiles:          []string{"README.md"},
		ChangedFilesTruncated: true,
	}
	got := policy.Classify(pr, 0, false)
	if got.State != StateBlockedPolicy {
		t.Fatalf("Classify() = %v, want StateBlockedPolicy for a truncated file list", got.State)
	}
	if !strings.Contains(got.Reason, "truncated") {
		t.Errorf("Reason = %q, want it to name truncation as the cause", got.Reason)
	}
}

// A complete list of routine files must still classify green, or every large
// ordinary PR becomes human-only.
func TestClassify_CompleteRoutineFileListStaysGreen(t *testing.T) {
	policy := NewPolicy()
	files := make([]string, 0, 120)
	for i := range 120 {
		files = append(files, fmt.Sprintf("internal/thing/file%d.go", i))
	}
	pr := PR{
		Number:           2,
		Mergeable:        "MERGEABLE",
		MergeStateStatus: "CLEAN",
		ChangedFiles:     files,
	}
	if got := policy.Classify(pr, 0, false); got.State == StateBlockedPolicy {
		t.Errorf("Classify() = StateBlockedPolicy (%s), want a complete routine list to stay mergeable", got.Reason)
	}
}

// TestClassify_MergeloopDeploymentConfigIsCarvedOut pins a gap found while
// raising the loop's own backpressure cap.
//
// The agent-control-surface carve-out is spelled `**/mergeloop/**`, which
// requires a path SEGMENT named mergeloop. The launchd template that configures
// the running loop is `deploy/launchd/com.dear-agent.mergeloop.plist`, where
// "mergeloop" appears only inside the filename. A PR changing only that file
// therefore classified as green, and the loop could autonomously merge a change
// to the very control that decides how much work it accepts, or whether it runs
// at all.
func TestClassify_MergeloopDeploymentConfigIsCarvedOut(t *testing.T) {
	paths := []string{
		"deploy/launchd/com.dear-agent.mergeloop.plist",
		"deploy/launchd/com.dear-agent.loop-tick.plist",
	}
	for _, path := range paths {
		pr := PR{
			Number: 1, MergeStateStatus: "CLEAN", Mergeable: "MERGEABLE",
			Checks:       []Check{reqCheck("ci", CheckPass)},
			ChangedFiles: []string{path},
		}
		cls := NewPolicy().Classify(pr, 0, false)
		if cls.State != StateBlockedPolicy {
			t.Errorf("Classify(%s) = %v, want %v: the loop must not autonomously merge "+
				"changes to its own deployment configuration", path, cls.State, StateBlockedPolicy)
		}
		if !strings.Contains(cls.Reason, path) {
			t.Errorf("reason should name the offending path, got %q", cls.Reason)
		}
	}
}
