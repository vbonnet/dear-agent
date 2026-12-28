package ops

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/pkg/cihealth"
)

const sampleRetro = `# DEAR Retro: 14-Day CI Red Streak on main

**Date:** 2026-05-09
**Severity:** High

---

## Define

` + "`main`" + ` SHOULD be green. CI is a regression-detection signal; when main
stays red, the team loses its automated answer to "did my change break anything?"

## Enforce

Root cause — compounding failures:

### gh pr merge --auto merges immediately on this repo

There are no required status checks gating merges. Every PR with red CI was
merged into main anyway, again and again.

### New stdlib CVEs against the pinned Go version

govulncheck started reporting advisories; this is a recurring policy gap.

## Refine

| # | Action | Owner | Status |
| - | ------ | ----- | ------ |
| 1 | Add required status checks to protect main (ce-abc1) | vb | open |
| 2 | Bump Go toolchain in PR #67 | vb | done |

- [ ] Wire branch protection so structural breakage cannot recur (ce-def2)
- [x] Document the merge-by-default footgun

Prior incident: ce-xyz9 covered the same root cause last month.
`

func writeTemp(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "RETRO.md")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write temp: %v", err)
	}
	return p
}

func TestAnalyzeRetro_AllLenses(t *testing.T) {
	p := writeTemp(t, sampleRetro)
	res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: p, AllLenses: true})
	if err != nil {
		t.Fatalf("AnalyzeRetro: %v", err)
	}

	if res.Title != "DEAR Retro: 14-Day CI Red Streak on main" {
		t.Errorf("title = %q", res.Title)
	}

	// Root cause: chain comes from the ### sub-headings under Enforce.
	if res.Lenses.RootCause == nil || len(res.Lenses.RootCause.Chain) != 2 {
		t.Fatalf("root cause chain = %+v", res.Lenses.RootCause)
	}
	if res.Lenses.RootCause.Summary == "" {
		t.Errorf("expected non-empty root cause summary")
	}

	// Recurrence: strong recurrence language + multiple prior bead refs → score 2.
	rec := res.Lenses.Recurrence
	if rec == nil || rec.Score != 2 {
		t.Fatalf("recurrence = %+v", rec)
	}
	if rec.Label != "recurring" {
		t.Errorf("recurrence label = %q", rec.Label)
	}
	// Only ce-xyz9 is cited as an earlier incident; ce-abc1 and ce-def2 are
	// this retro's follow-up actions, not prior occurrences.
	if got := strings.Join(rec.PriorInstances, ","); got != "ce-xyz9" {
		t.Errorf("prior instances = %v, want [ce-xyz9]", rec.PriorInstances)
	}

	// Remediation: should capture bead-tagged actions, the table rows, and checklist items.
	rem := res.Lenses.Remediation
	if rem == nil || len(rem.Actions) == 0 {
		t.Fatalf("remediation = %+v", rem)
	}
	var sawBead, sawPR bool
	for _, a := range rem.Actions {
		if a.Bead == "ce-abc1" {
			sawBead = true
		}
		if a.PR == "#67" {
			sawPR = true
		}
	}
	if !sawBead {
		t.Errorf("expected a remediation action tagged ce-abc1, got %+v", rem.Actions)
	}
	if !sawPR {
		t.Errorf("expected a remediation action tagged PR #67, got %+v", rem.Actions)
	}

	// Systemic: policy/structural language should dominate.
	sys := res.Lenses.Systemic
	if sys == nil || sys.Classification != "systemic" {
		t.Fatalf("systemic = %+v", sys)
	}
}

// Current headings: causes sit under Definitions, and Enforcement names checks.
// Reading Enforcement as the cause would report the prevention as the defect.
func TestAnalyzeRetro_CurrentHeadings(t *testing.T) {
	retro := "# DEAR Retro: main red\n\n## Definitions\n\nMain should be green.\n\n" +
		"- Merges were not gated\n- The toolchain was out of date\n\n" +
		"## Enforcement\n\n- Required status checks protect main (ce-abc1)\n\n" +
		"## Audit\n\nMain went green.\n\n## Retro\n\nGate first.\n"
	res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: writeTemp(t, retro), AllLenses: true})
	if err != nil {
		t.Fatalf("AnalyzeRetro: %v", err)
	}
	rc := res.Lenses.RootCause
	if rc.Summary != "Main should be green." {
		t.Errorf("summary = %q, want the Definitions prose", rc.Summary)
	}
	if got := strings.Join(rc.Chain, "|"); got != "Merges were not gated|The toolchain was out of date" {
		t.Errorf("chain = %q, want the Definitions items", got)
	}
	if acts := res.Lenses.Remediation.Actions; len(acts) != 1 || acts[0].Bead != "ce-abc1" {
		t.Errorf("remediation = %+v, want the Enforcement item", acts)
	}
}

// Numbered and lettered headings name the same parts.
func TestAnalyzeRetro_MarkedHeadings(t *testing.T) {
	for _, marks := range [][3]string{{"1. ", "2. ", "3. "}, {"D — ", "E — ", "A — "}, {"D: ", "E: ", "A: "}} {
		t.Run(marks[1], func(t *testing.T) {
			p := writeTemp(t, "# R\n\n## "+marks[0]+"Definitions\n\n- A typo broke startup\n\n"+
				"## "+marks[1]+"Enforcement\n\n- A startup check\n\n## "+marks[2]+"Audit\n\n- Fixed the name (PR #12)\n")
			res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: p, AllLenses: true})
			if err != nil {
				t.Fatalf("AnalyzeRetro: %v", err)
			}
			if got := strings.Join(res.Lenses.RootCause.Chain, "|"); got != "A typo broke startup" {
				t.Errorf("chain = %q, want the Definitions item", got)
			}
			if got := len(res.Lenses.Remediation.Actions); got != 2 {
				t.Errorf("actions = %+v, want the check and the fix", res.Lenses.Remediation.Actions)
			}
			if got := res.Lenses.Systemic.Classification; got != "one-off" {
				t.Errorf("classification = %q, want one-off", got)
			}
		})
	}
}

// A heading that only mentions causes, failures or enforcing is not the cause.
func TestAnalyzeRetro_OtherPartsAreNotTheRootCause(t *testing.T) {
	for _, heading := range []string{"Retro — root cause analysis for next time", "Audit — does it enforce the rule?", "Notes on enforcement", "Enforcement — catch a failure"} {
		t.Run(heading, func(t *testing.T) {
			p := writeTemp(t, "# R\n\n## Definitions\n\n- Merges were not gated\n\n## "+heading+"\n\n- Something else\n")
			res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: p, Lens: "root-cause"})
			if err != nil {
				t.Fatalf("AnalyzeRetro: %v", err)
			}
			if got := strings.Join(res.Lenses.RootCause.Chain, "|"); got != "Merges were not gated" {
				t.Errorf("chain = %q, want the Definitions item", got)
			}
		})
	}
}

// Criteria say what should be true, so they are never the cause. A labelled cause
// and ordinary defect items still are.
func TestAnalyzeRetro_CriteriaAreNotCauses(t *testing.T) {
	const rule = "- Every change must be tested\n"
	for _, tc := range []struct{ name, definitions, want string }{
		{"criteria heading", "## Definitions — acceptance criteria\n\n" + rule, ""},
		{"invariants heading", "## Definitions — invariants\n\n" + rule, ""},
		{"criteria label", "## Definitions\n\n**Acceptance criteria:**\n\n" + rule + "\n**What broke:**\n\n- A change was untested\n", "A change was untested"},
		{"criteria subsection", "## Definitions\n\n- A change was untested\n\n### Acceptance criteria\n\n" + rule, "A change was untested"},
		{"defect subsection first", "## Definitions\n\n### What broke\n\n- A change was untested\n\n### Acceptance criteria\n\n" + rule, "A change was untested"},
		{"defect subsection last", "## Definitions\n\n### Acceptance criteria\n\n" + rule + "\n### What broke\n\n- A change was untested\n", "A change was untested"},
		{"defect under a criteria heading", "## Definitions — invariants\n\n" + rule + "\n### What broke\n\n- A change was untested\n", "A change was untested"},
		{"nested criteria", "## Definitions\n\n- A change was untested\n\n### Acceptance criteria\n\n#### For merges\n\n" + rule, "A change was untested"},
		{"named findings", "## Definitions\n\n### 1. The gate never ran\n\n- evidence\n\n### Acceptance criteria\n\n" + rule, "The gate never ran"},
		{"numbered root cause", "## Definitions — acceptance criteria\n\n" + rule + "\n## Root cause\n\n1. The gate never ran\n", "The gate never ran"},
		{"root cause in prose", "## Definitions\n\n- A change was untested\n\n## Root cause\n\nThe gate never ran.\n", "The gate never ran."},
		{"root cause in the heading", "## Definitions — invariants\n\n" + rule + "\n## Root cause: the gate never ran\n", "the gate never ran"},
		{"cause before the first section", "**Root cause:** the gate never ran\n\n## Definitions\n\n- A change was untested\n", "the gate never ran"},
		{"placeholder root cause", "## Definitions\n\n- A change was untested\n\n## Root cause\n\nTBD\n", "A change was untested"},
		{"placeholder in the heading", "## Definitions\n\n- A change was untested\n\n## Root cause: TBD\n", "A change was untested"},
		{"placeholder heading over a list", "## Definitions\n\n- A change was untested\n\n## Root cause: TBD\n\n- The gate never ran\n", "The gate never ran"},
		{"placeholder label", "## Definitions\n\n- A change was untested\n- **Root cause:** TBD\n", "A change was untested"},
		{"placeholder with a promise", "## Definitions\n\n- A change was untested\n\n## Root cause\n\n- TBD after the vendor replies\n", "A change was untested"},
		{"two root causes in prose", "## Definitions\n\n- A change was untested\n\n## Root cause: CI\n\n## Root cause\n\nThe gate never ran.\n\n## Root cause 2\n\nThe image was stale.\n", "CI|The gate never ran.|The image was stale."},
		{"labelled cause in its section", "## Definitions\n\n- A change was untested\n\n## Root cause\n\n**Root cause:** the gate never ran\n", "the gate never ran"},
		{"root cause under a topic", "## Definitions\n\n- A change was untested\n\n## Root cause\n\n### In CI\n\n- The gate never ran\n", "The gate never ran"},
		{"template root cause", "## Definitions\n\n- A change was untested\n\n## Root cause: [describe the failure]\n", "A change was untested"},
		{"empty nested root cause", "## Definitions\n\n- A change was untested\n\n### Root cause\n\nTBD\n", "A change was untested"},
		{"empty root cause", "## Definitions\n\n- A change was untested\n\n## Root cause\n", "A change was untested"},
		{"colon outside bold", "## Definitions\n\n**Acceptance criteria**:\n\n" + rule, ""},
		{"plain label", "## Definitions\n\nAcceptance criteria:\n\n" + rule, ""},
		{"labelled item", "## Definitions\n\n- **Acceptance criteria:** every change is tested\n- A change was untested\n", "A change was untested"},
		{"separate sections", "## Definitions — invariants\n\n" + rule + "\n## Definitions — what broke\n\n- A change was untested\n", "A change was untested"},
		{"labelled cause", "## Definitions — invariants\n\n" + rule + "\n**Root cause:** the gate never ran\n", "the gate never ran"},
		{"violated invariant", "## Definitions — the invariant violated\n\n- A change was untested\n", "A change was untested"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writeTemp(t, "# R\n\n"+tc.definitions+"\n## Enforcement\n\nNone yet.\n")
			res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: p, Lens: "root-cause"})
			if err != nil {
				t.Fatalf("AnalyzeRetro: %v", err)
			}
			if got := strings.Join(res.Lenses.RootCause.Chain, "|"); got != tc.want {
				t.Errorf("chain = %q, want %q", got, tc.want)
			}
		})
	}
}

// With nothing listed under Definitions, no other part stands in for the cause.
func TestAnalyzeRetro_NoCauseFromOtherParts(t *testing.T) {
	for _, tc := range []struct{ name, retro string }{
		{"check that catches a failure", "# R\n\n## Definitions\n\nMain broke.\n\n## Enforcement — catch a failure\n\n- A check\n"},
		{"incident brief", cihealth.Retro{FailingCheck: "Build", Finding: cihealth.Finding{Class: cihealth.ClassSelectionGap, Summary: "Skipped."}}.Body()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: writeTemp(t, tc.retro), Lens: "root-cause"})
			if err != nil {
				t.Fatalf("AnalyzeRetro: %v", err)
			}
			if got := res.Lenses.RootCause.Chain; len(got) != 0 {
				t.Errorf("chain = %q, want none", got)
			}
		})
	}
}

// The synthesis keeps a fix's pull request when it sits in its own column.
func TestAnalyzeRetro_AuditTableReferenceReachesSynthesis(t *testing.T) {
	p := writeTemp(t, "# R\n\n## Definitions\n\nMain broke.\n\n## Audit\n\n| Pin the toolchain | #123 |\n")
	res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: p, AllLenses: true})
	if err != nil {
		t.Fatalf("AnalyzeRetro: %v", err)
	}
	if got := strings.Join(res.Synthesis.KeyActions, "|"); got != "[#123] Pin the toolchain" {
		t.Errorf("key actions = %q, want the fix with its pull request", got)
	}
}

// Definitions can list acceptance criteria, which are not causes.
func TestAnalyzeRetro_LabelledCauseBeatsDefinitionsItems(t *testing.T) {
	p := writeTemp(t, "# R\n\n## Definitions\n\n- Main stays green\n- Every merge is gated\n\n"+
		"**Root cause:** the gate never ran\n\n## Enforcement\n\nNone yet.\n")
	res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: p, Lens: "root-cause"})
	if err != nil {
		t.Fatalf("AnalyzeRetro: %v", err)
	}
	if got := strings.Join(res.Lenses.RootCause.Chain, "|"); got != "the gate never ran" {
		t.Errorf("chain = %q, want the labelled cause", got)
	}
}

// Current retros record fixes under Audit, next to verification results. Only
// entries that link a pull request or a bead are fixes, and an older retro's
// Audit section, which held findings, is not read for them.
func TestAnalyzeRetro_AuditFixes(t *testing.T) {
	audit := "## Audit\n\n- Pin the toolchain (PR #123)\n- Main went green\n\n" +
		"| Change | PR | Bead |\n| --- | --- | --- |\n| Gate merges on checks | #124 | ce-gate1 |\n" +
		"| Retry it | [change](https://github.com/o/r/pull/125) | |\n| Log it | https://github.com/o/r/pull/7 | |\n" +
		"\n- Cache it ([change](https://github.com/o/r/pull/126))\n- See https://github.com/o/r/actions/runs/99\n"
	for _, tc := range []struct{ name, first, want string }{
		{"current", "## Definitions\n\nMain broke.\n\n## Enforcement\n\nNone yet.\n\n", "Gate merges on checks [#124 ce-gate1]|Retry it [#125 ]|Log it [#7 ]|Pin the toolchain (PR #123) [#123 ]|" +
			"Cache it ([change](https://github.com/o/r/pull/126)) [#126 ]"},
		{"older", "## Define\n\nMain broke.\n\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writeTemp(t, "# R\n\n"+tc.first+audit)
			res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: p, Lens: "remediation"})
			if err != nil {
				t.Fatalf("AnalyzeRetro: %v", err)
			}
			var got []string
			for _, a := range res.Lenses.Remediation.Actions {
				got = append(got, a.Description+" ["+a.PR+" "+a.Bead+"]")
			}
			if strings.Join(got, "|") != tc.want {
				t.Errorf("actions = %q, want %q", got, tc.want)
			}
		})
	}
}

// An Audit entry is a fix only when it links a pull request or a bead, and the
// first reference in reading order is the one that counts.
func TestAnalyzeRetro_AuditReferences(t *testing.T) {
	for _, tc := range []struct{ entry, want string }{
		{"PR #123", "#123"},
		{"[change](https://github.com/o/r/pull/123)", "#123"},
		{"https://github.com/o/r/pull/7/files, then #456", "#7"},
		{"#45, then https://github.com/o/r/pull/123", "#45"},
		{"<https://github.com/o/r/pull/123>.", "#123"},
		{"https://github.com/o/r/blob/main/docs/pull/123", ""},
		{"https://example.com/o/r/pull/123", ""},
		{"https://github.com/o/r/issues/9#123", ""},
		{"https://github.com/o/r/issues/9#issuecomment-123", ""},
	} {
		t.Run(tc.entry, func(t *testing.T) {
			p := writeTemp(t, "# R\n\n## Definitions\n\nMain broke.\n\n## Audit\n\n- Pinned it: "+tc.entry+"\n")
			res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: p, Lens: "remediation"})
			if err != nil {
				t.Fatalf("AnalyzeRetro: %v", err)
			}
			got := ""
			if acts := res.Lenses.Remediation.Actions; len(acts) > 0 {
				got = acts[0].PR
			}
			if got != tc.want {
				t.Errorf("PR = %q, want %q", got, tc.want)
			}
		})
	}
}

// A subsection stays in its DEAR part, and the next sibling or higher heading ends
// the part. Audit keeps to entries that link a fix, at any depth.
func TestAnalyzeRetro_SubsectionsStayInTheirPart(t *testing.T) {
	const pin = "- Pin the toolchain (PR #123)\n- Ran the suite twice\n"
	tests := []struct {
		name, body string
		want       []string
	}{
		{"enforcement", "## Enforcement\n\n" + pin, []string{"Pin the toolchain (PR #123)", "Ran the suite twice"}},
		{"enforcement subsection", "## Enforcement\n\n### Browser\n\n" + pin, []string{"Pin the toolchain (PR #123)", "Ran the suite twice"}},
		{"audit", "## Audit\n\n" + pin, []string{"Pin the toolchain (PR #123)"}},
		{"audit subsection", "## Audit\n\n### Browser\n\n" + pin, []string{"Pin the toolchain (PR #123)"}},
		{"audit, two levels down", "## Audit\n\n### Browser\n\n#### Linux\n\n" + pin, []string{"Pin the toolchain (PR #123)"}},
		{"audit follow-on heading in enforcement", "## Enforcement\n\n### Auditing the runner\n\n- Pin the toolchain\n", []string{"Pin the toolchain"}},
		{"parts nested in a wrapper", "## Audit\n\n### Enforcement\n\n- Pin the toolchain\n\n### Audit (what was fixed)\n\n- Ran it\n", []string{"Pin the toolchain"}},
		{"audit subsection named after fixes", "## Audit\n\n### Fixes\n\n" + pin, []string{"Pin the toolchain (PR #123)"}},
		{"audit heading that mentions fixes", "## Audit — fixes\n\n" + pin, []string{"Pin the toolchain (PR #123)"}},
		{"audit checklist", "## Audit\n\n- [x] Ran the suite\n- [x] Pin the toolchain (PR #123)\n", []string{"[x] Pin the toolchain (PR #123)"}},
		{"placeholder check", "## Enforcement\n\n- None yet\n", nil},
		{"enforcement table", "## Enforcement\n\n| Check | Where |\n| --- | --- |\n| Pin the toolchain | CI |\n", []string{"Pin the toolchain"}},
		{"prevention subsection", "## Retro\n\n### Prevention\n\n#### Runner\n\n- Pin the toolchain\n", []string{"Pin the toolchain"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			retro := "# Retro: gate\n\n## Definitions\n\n- The gate never ran\n\n" + tt.body + "\n## Notes\n\n- Seen again (PR #9)\n"
			res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: writeTemp(t, retro), AllLenses: true})
			if err != nil {
				t.Fatalf("AnalyzeRetro: %v", err)
			}
			var got []string
			for _, a := range res.Lenses.Remediation.Actions {
				got = append(got, a.Description)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("actions = %q, want %q", got, tt.want)
			}
			if chain := res.Lenses.RootCause.Chain; !slices.Equal(chain, []string{"The gate never ran"}) {
				t.Errorf("chain = %q", chain)
			}
		})
	}
}

// A subsection of Enforcement, Audit or Retro is not a cause because its heading
// mentions a failure or a gap.
func TestAnalyzeRetro_NoCauseFromSubsectionsOfOtherParts(t *testing.T) {
	for _, part := range []string{"Enforcement", "Audit", "Retro"} {
		retro := "# Retro: gate\n\n## " + part + "\n\n### Failure modes covered\n\n- Added a retry test\n\n## Enforcement\n\nNone yet.\n"
		res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: writeTemp(t, retro), AllLenses: true})
		if err != nil {
			t.Fatalf("AnalyzeRetro: %v", err)
		}
		if chain := res.Lenses.RootCause.Chain; len(chain) != 0 {
			t.Errorf("%s: chain = %q, want none", part, chain)
		}
	}
}

// The Enforcement label is in every current retro, so it says nothing about
// whether a failure is systemic. Prose about enforcement still does.
func TestAnalyzeRetro_EnforcementLabelIsNotSystemicEvidence(t *testing.T) {
	for _, tc := range []struct{ name, enforcement, want string }{
		{"heading", "## Enforcement\n\nNone yet.\n", "one-off"},
		{"bold label", "- **Enforcement:** none yet\n", "one-off"},
		{"quoted name", "`Enforcement` is empty.\n", "one-off"},
		{"prose", "## Enforcement\n\nNothing enforces the rule.\n", "systemic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writeTemp(t, "# R\n\n## Definitions\n\nA typo broke startup.\n\n"+tc.enforcement)
			res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: p, Lens: "systemic"})
			if err != nil {
				t.Fatalf("AnalyzeRetro: %v", err)
			}
			if got := res.Lenses.Systemic.Classification; got != tc.want {
				t.Errorf("classification = %q, want %q (%s)", got, tc.want, res.Lenses.Systemic.Reason)
			}
		})
	}
}

// An explicit root-cause heading still wins over Definitions, wherever it sits.
func TestAnalyzeRetro_RootCauseHeadingBeatsDefinitions(t *testing.T) {
	retro := "# R\n\n## Definitions\n\n- what broke\n\n## Enforcement\n\n- a check\n\n## Root cause\n\n- the cause\n"
	res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: writeTemp(t, retro), Lens: "root-cause"})
	if err != nil {
		t.Fatalf("AnalyzeRetro: %v", err)
	}
	if got := strings.Join(res.Lenses.RootCause.Chain, "|"); got != "the cause" {
		t.Errorf("chain = %q, want the root-cause section's items", got)
	}
}

func TestAnalyzeRetro_SingleLens(t *testing.T) {
	p := writeTemp(t, sampleRetro)
	res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: p, Lens: "root-cause"})
	if err != nil {
		t.Fatalf("AnalyzeRetro: %v", err)
	}
	if res.Lenses.RootCause == nil {
		t.Fatal("expected root cause lens")
	}
	if res.Lenses.Recurrence != nil || res.Lenses.Remediation != nil || res.Lenses.Systemic != nil {
		t.Errorf("expected only root-cause lens populated, got %+v", res.Lenses)
	}
}

func TestAnalyzeRetro_LensAliases(t *testing.T) {
	p := writeTemp(t, sampleRetro)
	for _, alias := range []string{"recur", "frequency", "recurrence"} {
		res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: p, Lens: alias})
		if err != nil {
			t.Fatalf("alias %q: %v", alias, err)
		}
		if res.Lenses.Recurrence == nil {
			t.Errorf("alias %q did not resolve to recurrence lens", alias)
		}
	}
}

func TestAnalyzeRetro_NovelRecurrence(t *testing.T) {
	novel := "# One-off typo fix\n\n## Define\n\nA single config typo broke startup. Isolated, context-specific manual error.\n"
	p := writeTemp(t, novel)
	res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: p, AllLenses: true})
	if err != nil {
		t.Fatalf("AnalyzeRetro: %v", err)
	}
	if res.Lenses.Recurrence.Score != 0 {
		t.Errorf("expected novel score 0, got %d", res.Lenses.Recurrence.Score)
	}
	if res.Lenses.Systemic.Classification != "one-off" {
		t.Errorf("expected one-off classification, got %q", res.Lenses.Systemic.Classification)
	}
}

// One incident with its own bead and two follow-up beads is not recurring:
// bead references alone are not evidence of earlier occurrences.
func TestAnalyzeRetro_FollowUpBeadsAreNotRecurrence(t *testing.T) {
	retro := "# Retro: config typo broke startup (ce-own1)\n\n## Define\n\nA config typo broke startup.\n\n" +
		"## Refine\n\n- [ ] Validate config at load (ce-fix1)\n- [ ] Add a startup smoke test (ce-fix2)\n"
	res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: writeTemp(t, retro), AllLenses: true})
	if err != nil {
		t.Fatalf("AnalyzeRetro: %v", err)
	}
	rec := res.Lenses.Recurrence
	if len(rec.PriorInstances) != 0 || rec.Score != 0 {
		t.Fatalf("recurrence = %+v, want score 0 and no prior instances", rec)
	}
}

// Beads under a heading about earlier incidents count as prior instances.
func TestAnalyzeRetro_PriorSectionBeadsCount(t *testing.T) {
	retro := "# Retro: flaky merge gate\n\n## Previous incidents\n\n- ce-old1\n- ce-old2\n\n## Refine\n\n- [ ] Pin the gate (ce-new1)\n"
	res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: writeTemp(t, retro), AllLenses: true})
	if err != nil {
		t.Fatalf("AnalyzeRetro: %v", err)
	}
	rec := res.Lenses.Recurrence
	if got := strings.Join(rec.PriorInstances, ","); got != "ce-old1,ce-old2" || rec.Score != 2 {
		t.Fatalf("recurrence = %+v, want [ce-old1 ce-old2] and score 2", rec)
	}
}

// A prior-incident section keeps its subsections, and a heading that names an
// earlier bead counts that bead.
func TestAnalyzeRetro_PriorSectionSubsectionsAndHeadings(t *testing.T) {
	retro := "# Retro: flaky merge gate\n\n## Previous incidents\n\n### Startup failure\n\nSee ce-old1.\n\n" +
		"### Cache poisoning\n\nSee ce-old2.\n\n## Previous incident: ce-old3\n\nSame gate.\n\n" +
		"## Refine\n\n- [ ] Pin the gate (ce-new1)\n"
	res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: writeTemp(t, retro), AllLenses: true})
	if err != nil {
		t.Fatalf("AnalyzeRetro: %v", err)
	}
	rec := res.Lenses.Recurrence
	if got := strings.Join(rec.PriorInstances, ","); got != "ce-old1,ce-old2,ce-old3" || rec.Score != 2 {
		t.Fatalf("recurrence = %+v, want [ce-old1 ce-old2 ce-old3] and score 2", rec)
	}
}

// A citation soft-wrapped across lines counts, but a prior-reference word in
// one list item does not pull in the beads of the next item.
func TestAnalyzeRetro_SoftWrappedCitationAndListItems(t *testing.T) {
	retro := "# Retro: flaky merge gate (ce-own1)\n\n## Define\n\nThis failure was previously documented in\nce-old1 and ce-old2.\n\n" +
		"## Refine\n\n- [ ] Same fix as earlier, kept for reference\n- [ ] Pin the gate (ce-new1)\n"
	res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: writeTemp(t, retro), AllLenses: true})
	if err != nil {
		t.Fatalf("AnalyzeRetro: %v", err)
	}
	rec := res.Lenses.Recurrence
	if got := strings.Join(rec.PriorInstances, ","); got != "ce-old1,ce-old2" {
		t.Fatalf("PriorInstances = %v, want [ce-old1 ce-old2]", rec.PriorInstances)
	}
}

// A prose lead-in such as "Prior incidents:" covers the list under it, and
// stops at the next paragraph.
func TestAnalyzeRetro_PriorLeadInList(t *testing.T) {
	retro := "# Retro: flaky merge gate (ce-own1)\n\n## Define\n\nPrior incidents:\n- ce-old1\n\n- ce-old2\n\n" +
		"Follow-ups we filed:\n- ce-new1\n"
	res, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: writeTemp(t, retro), AllLenses: true})
	if err != nil {
		t.Fatalf("AnalyzeRetro: %v", err)
	}
	rec := res.Lenses.Recurrence
	if got := strings.Join(rec.PriorInstances, ","); got != "ce-old1,ce-old2" {
		t.Fatalf("PriorInstances = %v, want [ce-old1 ce-old2]", rec.PriorInstances)
	}
}

func TestAnalyzeRetro_Errors(t *testing.T) {
	if _, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: ""}); err == nil {
		t.Error("expected error for empty input path")
	}
	if _, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: "/nonexistent/RETRO.md", AllLenses: true}); err == nil {
		t.Error("expected error for missing file")
	}
	p := writeTemp(t, sampleRetro)
	if _, err := AnalyzeRetro(&AnalyzeRetroRequest{InputPath: p, Lens: "bogus"}); err == nil {
		t.Error("expected error for unknown lens")
	}
}
