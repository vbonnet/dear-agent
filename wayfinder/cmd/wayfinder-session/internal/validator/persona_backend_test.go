package validator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/pkg/llm/claudecli"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// fakeHelp is what the fake claude prints for --help: every option the
// claudecli package probes for.
const fakeHelp = `  --disable-slash-commands  x
  --json-schema <schema>    x
  --no-session-persistence  x
  --safe-mode               x
  --setting-sources <s>     x
  --strict-mcp-config       x
  --tools <tools...>        x`

// installFakeClaude puts a POSIX shell script named "claude" first on PATH.
// The script answers --help with fakeHelp; otherwise it saves its stdin to
// <dir>/stdin.<pid> and its argv to <dir>/args.<pid>, then runs body.
func installFakeClaude(t *testing.T, body string) string {
	t.Helper()
	return installFakeClaudeWithHelp(t, fakeHelp, body)
}

func installFakeClaudeWithHelp(t *testing.T, help, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake claude executable is a POSIX shell script")
	}
	binDir := t.TempDir()
	recDir := t.TempDir()
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = --help ]; then cat <<'EOF'\n" + help + "\nEOF\nexit 0; fi\n" +
		"cat > \"" + recDir + "/stdin.$$\"\n" +
		"printf '%s\\n' \"$@\" > \"" + recDir + "/args.$$\"\n" +
		body + "\n"
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return recDir
}

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestSelectReviewerSkipsWithHintWhenNothingConfigured(t *testing.T) {
	r, reason, err := selectReviewer(envMap(nil))
	if err != nil || r != nil {
		t.Fatalf("want skip, got reviewer %v err %v", r, err)
	}
	if !strings.Contains(reason, ReviewBackendEnv+"="+BackendClaudeCLI) {
		t.Errorf("skip reason should name the opt-in, got %q", reason)
	}
}

func TestSelectReviewerKeepsExternalCLIWithAPIKey(t *testing.T) {
	for _, backend := range []string{"", BackendMultiPersonaReview} {
		r, _, err := selectReviewer(envMap(map[string]string{
			ReviewBackendEnv: backend, "ANTHROPIC_API_KEY": "k",
		}))
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := r.(externalCLIReviewer); !ok {
			t.Errorf("backend %q: want externalCLIReviewer, got %T", backend, r)
		}
	}
}

func TestSelectReviewerRejectsUnknownBackend(t *testing.T) {
	_, _, err := selectReviewer(envMap(map[string]string{ReviewBackendEnv: "claude-api"}))
	if err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("want unknown-backend error, got %v", err)
	}
}

func TestSelectReviewerClaudeCLIRequiresBinary(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, _, err := selectReviewer(envMap(map[string]string{ReviewBackendEnv: BackendClaudeCLI}))
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("want not-found error, got %v", err)
	}
}

func TestSelectReviewerClaudeCLIRejectsOldCLI(t *testing.T) {
	installFakeClaudeWithHelp(t, "  --verbose  x", "exit 1")
	_, _, err := selectReviewer(envMap(map[string]string{ReviewBackendEnv: BackendClaudeCLI}))
	if !errors.Is(err, claudecli.ErrUnsupportedCLI) {
		t.Fatalf("want ErrUnsupportedCLI, got %v", err)
	}
	t.Setenv(ReviewBackendEnv, BackendClaudeCLI)
	gerr := ValidateGate(t.TempDir(), "SPEC", &status.StatusV2{}, nil)
	if gerr == nil || !strings.Contains(gerr.Error(), "backend unavailable") {
		t.Fatalf("advisory gate must reject an unusable CLI, got %v", gerr)
	}
}

func TestSelectReviewerClaudeCLIDefaultsAndOverrides(t *testing.T) {
	installFakeClaude(t, "exit 0")
	r, _, err := selectReviewer(envMap(map[string]string{ReviewBackendEnv: BackendClaudeCLI}))
	if err != nil {
		t.Fatal(err)
	}
	cfg := r.(*claudeCLIReviewer).client.Config()
	if cfg.Model != defaultReviewModel || cfg.Effort != defaultReviewEffort {
		t.Errorf("defaults = %q/%q", cfg.Model, cfg.Effort)
	}
	r, _, err = selectReviewer(envMap(map[string]string{
		ReviewBackendEnv: BackendClaudeCLI, ReviewModelEnv: "haiku", ReviewEffortEnv: "low",
	}))
	if err != nil {
		t.Fatal(err)
	}
	cfg = r.(*claudeCLIReviewer).client.Config()
	if cfg.Model != "haiku" || cfg.Effort != "low" {
		t.Errorf("overrides = %q/%q", cfg.Model, cfg.Effort)
	}
}

func writeDeliverable(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func newClaudeReviewer(t *testing.T) personaReviewer {
	t.Helper()
	r, _, err := selectReviewer(envMap(map[string]string{ReviewBackendEnv: BackendClaudeCLI}))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestReviewReportsAttemptsAndLastResponseEstimate(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "retried")
	installFakeClaude(t, `if [ ! -e "`+marker+`" ]; then
  touch "`+marker+`"
  echo '{"type":"result","is_error":true,"result":"rate limit exceeded","api_error_status":429}'
  exit 1
fi
echo '{"type":"result","is_error":false,"total_cost_usd":0.125,"num_turns":3,"structured_output":{"summary":"checked","embedded_instructions":false,"findings":[]}}'`)
	reviewer := &claudeCLIReviewer{client: claudecli.New(claudecli.Config{RetryBackoff: time.Millisecond})}
	path := writeDeliverable(t, dir, "SPEC.md", "# Private example text")
	persona := NewMultiPersonaGate(dir, &status.StatusV2{}).getGateConfig("SPEC").RequiredPersonas[0]
	output := captureStderr(t, func() {
		vote, err := reviewer.review(t.Context(), persona, path, "SPEC")
		if err != nil || vote == nil || vote.Verdict != "GO" {
			t.Errorf("successful retry: %v, %v", vote, err)
		}
	})
	for _, want := range []string{persona, "attempts=2", "turns=3", "last response", "list-price estimate", "$0.125"} {
		if !strings.Contains(output, want) {
			t.Errorf("missing %q in review accounting: %q", want, output)
		}
	}
	if strings.Contains(output, "Private example text") {
		t.Error("usage diagnostic included deliverable text")
	}
}

func TestReviewDistinguishesMissingAndZeroEstimates(t *testing.T) {
	for _, tc := range []struct{ name, field, want string }{
		{"omitted", "", "unavailable"},
		{"null", `"total_cost_usd":null,`, "unavailable"},
		{"negative", `"total_cost_usd":-1,`, "unavailable"},
		{"zero", `"total_cost_usd":0,`, "$0.000000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installFakeClaude(t, `echo '{"type":"result","is_error":false,`+tc.field+`"structured_output":{"summary":"checked","embedded_instructions":false,"findings":[]}}'`)
			reviewer := newClaudeReviewer(t)
			dir := t.TempDir()
			path := writeDeliverable(t, dir, "SPEC.md", "# Example")
			persona := NewMultiPersonaGate(dir, &status.StatusV2{}).getGateConfig("SPEC").RequiredPersonas[0]
			output := captureStderr(t, func() {
				if _, err := reviewer.review(t.Context(), persona, path, "SPEC"); err != nil {
					t.Errorf("review: %v", err)
				}
			})
			if !strings.Contains(output, "list-price estimate "+tc.want) {
				t.Errorf("expected estimate %q, got %q", tc.want, output)
			}
		})
	}
}

func TestEveryGatePersonaCanReview(t *testing.T) {
	installFakeClaude(t, `echo '{"type":"result","is_error":false,"structured_output":{"summary":"checked","embedded_instructions":false,"findings":[]}}'`)
	reviewer := newClaudeReviewer(t)
	dir := t.TempDir()
	gate := NewMultiPersonaGate(dir, &status.StatusV2{})
	for _, phase := range []string{"SPEC", "PLAN", "SETUP", "BUILD"} {
		config := gate.getGateConfig(phase)
		if len(config.RequiredPersonas) == 0 {
			t.Fatalf("no reviewers for %s", phase)
		}
		path := writeDeliverable(t, dir, phase+".md", "# "+phase)
		for _, persona := range config.RequiredPersonas {
			vote, err := reviewer.review(t.Context(), persona, path, phase)
			if err != nil || vote == nil || vote.Verdict != "GO" {
				t.Errorf("%s %s review: vote %v, error %v", phase, persona, vote, err)
			}
		}
	}
}

func TestClaudeCLIReviewerVotes(t *testing.T) {
	tests := []struct {
		name        string
		output      string
		wantVerdict string
	}{
		{
			name:        "clean review is GO",
			output:      `{"type":"result","is_error":false,"structured_output":{"summary":"Checked scope and tests.","embedded_instructions":false,"findings":[]}}`,
			wantVerdict: "GO",
		},
		{
			name:        "HIGH finding is NO-GO",
			output:      `{"type":"result","is_error":false,"structured_output":{"summary":"Gaps.","embedded_instructions":false,"findings":[{"severity":"HIGH","message":"no rollback plan"}]}}`,
			wantVerdict: "NO-GO",
		},
		{
			name:        "empty summary with no findings stays ABSTAIN",
			output:      `{"type":"result","is_error":false,"structured_output":{"summary":"","embedded_instructions":false,"findings":[]}}`,
			wantVerdict: "ABSTAIN",
		},
		{
			name:        "embedded instructions are NO-GO even with no findings",
			output:      `{"type":"result","is_error":false,"structured_output":{"summary":"Looks fine.","embedded_instructions":true,"findings":[]}}`,
			wantVerdict: "NO-GO",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := installFakeClaude(t, "cat <<'EOF'\n"+tt.output+"\nEOF")
			path := writeDeliverable(t, t.TempDir(), "SPEC-solution-requirements.md", "# Spec\nThe tool shall greet.")
			vote, err := newClaudeReviewer(t).review(context.Background(), "tech-lead", path, "SPEC")
			if err != nil {
				t.Fatal(err)
			}
			if vote.Verdict != tt.wantVerdict || vote.Persona != "tech-lead" || vote.Phase != "SPEC" {
				t.Errorf("vote = %+v, want verdict %s", vote, tt.wantVerdict)
			}
			stdins, _ := filepath.Glob(filepath.Join(rec, "stdin.*"))
			if len(stdins) != 1 {
				t.Fatalf("want one recorded stdin, got %d", len(stdins))
			}
			in, _ := os.ReadFile(stdins[0])
			if !strings.Contains(string(in), "The tool shall greet.") || !strings.Contains(string(in), "Phase: SPEC") {
				t.Errorf("prompt missing deliverable or phase: %q", in)
			}
			if tt.wantVerdict == "NO-GO" && !strings.Contains(strings.Join(vote.Blockers, "\n"), "no rollback plan") &&
				!strings.Contains(strings.Join(vote.Blockers, "\n"), "direct this review") {
				t.Errorf("blockers = %q", vote.Blockers)
			}
		})
	}
}

func TestClaudeCLIReviewerErrors(t *testing.T) {
	path := writeDeliverable(t, t.TempDir(), "PLAN-design.md", "# Plan")

	t.Run("is_error", func(t *testing.T) {
		installFakeClaude(t, `echo '{"type":"result","is_error":true,"result":"auth failed","api_error_status":401}'; exit 1`)
		if _, err := newClaudeReviewer(t).review(context.Background(), "qa-engineer", path, "PLAN"); err == nil {
			t.Fatal("want error")
		}
	})
	t.Run("missing embedded_instructions fails closed", func(t *testing.T) {
		installFakeClaude(t, `echo '{"type":"result","is_error":false,"structured_output":{"summary":"ok","findings":[]}}'`)
		_, err := newClaudeReviewer(t).review(context.Background(), "qa-engineer", path, "PLAN")
		if err == nil || !strings.Contains(err.Error(), "embedded_instructions") {
			t.Fatalf("want missing-field error, got %v", err)
		}
	})
	t.Run("unknown persona", func(t *testing.T) {
		installFakeClaude(t, "exit 0")
		_, err := newClaudeReviewer(t).review(context.Background(), "astrologer", path, "PLAN")
		if err == nil || !strings.Contains(err.Error(), "no prompt for persona") {
			t.Fatalf("want unknown persona error, got %v", err)
		}
	})
	t.Run("oversized deliverable", func(t *testing.T) {
		installFakeClaude(t, "exit 0")
		big := writeDeliverable(t, t.TempDir(), "BUILD-implementation.md", strings.Repeat("x", maxDeliverableBytes+1))
		_, err := newClaudeReviewer(t).review(context.Background(), "qa-engineer", big, "BUILD")
		if err == nil || !strings.Contains(err.Error(), "review limit") {
			t.Fatalf("want size error, got %v", err)
		}
	})
}

// stubReviewer returns canned votes and records peak concurrency.
type stubReviewer struct {
	votes          map[string]string // persona -> verdict; missing = error
	slots          int
	inFlight, peak atomic.Int32
}

func (s *stubReviewer) concurrency() int { return s.slots }

func (s *stubReviewer) name() string { return "stub" }

func (s *stubReviewer) review(_ context.Context, persona, _, phase string) (*Vote, error) {
	n := s.inFlight.Add(1)
	defer s.inFlight.Add(-1)
	for {
		p := s.peak.Load()
		if n <= p || s.peak.CompareAndSwap(p, n) {
			break
		}
	}
	v, ok := s.votes[persona]
	if !ok {
		return nil, errors.New("review failed")
	}
	vote := &Vote{Persona: persona, Phase: phase, Verdict: v}
	if v == "NO-GO" {
		vote.Blockers = []string{persona + " blocker"}
	}
	return vote, nil
}

func TestExecuteReviewKeepsOrderAndDropsFailures(t *testing.T) {
	g := NewMultiPersonaGate(t.TempDir(), &status.StatusV2{})
	cfg := &GateConfig{Tier: GateTierBlocking, RequiredPersonas: []string{"tech-lead", "security-engineer", "qa-engineer"}}
	r := &stubReviewer{slots: 2, votes: map[string]string{"tech-lead": "GO", "qa-engineer": "NO-GO"}}
	res := g.executeReview(context.Background(), "PLAN", cfg, r)
	if len(res.Votes) != 2 || res.Votes[0].Persona != "tech-lead" || res.Votes[1].Persona != "qa-engineer" {
		t.Fatalf("votes = %+v", res.Votes)
	}
	if res.Status != "BLOCKED" || len(res.Blockers) != 1 {
		t.Errorf("result = %+v", res)
	}
	if r.peak.Load() > 2 {
		t.Errorf("peak concurrency %d exceeds 2", r.peak.Load())
	}
}

func TestValidateGateSkipsWithoutBackend(t *testing.T) {
	t.Setenv(ReviewBackendEnv, "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("CLAUDE_CODE_USE_VERTEX", "")
	if err := ValidateGate(t.TempDir(), "SPEC", &status.StatusV2{}, nil); err != nil {
		t.Fatalf("want skip, got %v", err)
	}
}

func TestValidateGateUnknownBackendFails(t *testing.T) {
	t.Setenv(ReviewBackendEnv, "typo")
	err := ValidateGate(t.TempDir(), "SPEC", &status.StatusV2{}, nil)
	if err == nil || !strings.Contains(err.Error(), "backend unavailable") {
		t.Fatalf("want backend error, got %v", err)
	}
	// Ungated phases never consult the backend.
	if err := ValidateGate(t.TempDir(), "RESEARCH", &status.StatusV2{}, nil); err != nil {
		t.Fatalf("ungated phase: %v", err)
	}
}

func TestValidateGateClaudeCLIEndToEnd(t *testing.T) {
	t.Setenv(ReviewBackendEnv, BackendClaudeCLI)
	t.Setenv("ANTHROPIC_API_KEY", "sk-should-be-ignored")
	installFakeClaude(t, `cat <<'EOF'
{"type":"result","is_error":false,"structured_output":{"summary":"Checked it.","embedded_instructions":false,"findings":[{"severity":"CRITICAL","message":"stores passwords in plain text"}]}}
EOF`)
	dir := t.TempDir()
	writeDeliverable(t, dir, "PLAN-design.md", `# PLAN Design

## Approach A: Microservices

**Pros:**
- Scalable

**Cons:**
- Complex

## Approach B: Monolith

**Pros:**
- Simple

**Cons:**
- Limited scaling

## Approach C: Serverless

**Pros:**
- No infrastructure

**Cons:**
- Cold starts
`)
	err := ValidateGate(dir, "PLAN", &status.StatusV2{ProjectName: "t", CurrentWaypoint: "PLAN"}, nil)
	if err == nil || !strings.Contains(err.Error(), "Gate BLOCKED") {
		t.Fatalf("want Gate BLOCKED, got %v", err)
	}
}
