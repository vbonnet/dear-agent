package reflection

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// sampleRetro builds a minimal DEAR retro document for tests.
func sampleRetro(title, severity, rootCause, remediation string) string {
	return strings.Join([]string{
		"# " + title,
		"",
		"- **Date:** 2026-06-17",
		"- **Severity:** " + severity,
		"",
		"## Audit",
		"",
		"- " + rootCause,
		"",
		"## Retro",
		"",
		"- " + remediation,
		"",
	}, "\n")
}

func TestParseRetroArtifact(t *testing.T) {
	content := sampleRetro(
		"Mergeloop never resolved review threads",
		"P1",
		"the mergeloop never resolved gemini review threads blocking merge",
		"wire automatic gemini thread resolution into the mergeloop",
	)
	a := ParseRetroArtifact("/tmp/retro-mergeloop.md", content)

	if a.Title != "Mergeloop never resolved review threads" {
		t.Errorf("Title = %q", a.Title)
	}
	if a.Severity != "P1" {
		t.Errorf("Severity = %q, want P1", a.Severity)
	}
	if len(a.RootCauses) != 1 {
		t.Fatalf("RootCauses = %v, want 1", a.RootCauses)
	}
	if !strings.Contains(a.RootCauses[0], "review threads") {
		t.Errorf("RootCauses[0] = %q", a.RootCauses[0])
	}
	if len(a.Remediations) != 1 {
		t.Fatalf("Remediations = %v, want 1", a.Remediations)
	}
	if !strings.Contains(a.Remediations[0], "thread resolution") {
		t.Errorf("Remediations[0] = %q", a.Remediations[0])
	}
}

func TestParseRetroArtifactInlineRootCause(t *testing.T) {
	content := strings.Join([]string{
		"# Inline root cause retro",
		"## Audit",
		"**Root cause:** the dispatch loop spawned duplicate workers concurrently",
		"",
	}, "\n")
	a := ParseRetroArtifact("/tmp/inline.md", content)
	if len(a.RootCauses) != 1 {
		t.Fatalf("RootCauses = %v, want 1", a.RootCauses)
	}
	if !strings.Contains(a.RootCauses[0], "dispatch loop spawned duplicate workers") {
		t.Errorf("RootCauses[0] = %q", a.RootCauses[0])
	}
}

// Current retros name causes under Definitions and fixes under Audit. Reading
// Audit for causes would cluster successful fixes as failure patterns.
func TestParseRetroArtifactCurrentHeadings(t *testing.T) {
	content := strings.Join([]string{
		"# Current headings",
		"## Definitions — what broke",
		"- merges were not gated on required checks",
		"1. the toolchain was behind its security release",
		"## Enforcement",
		"- required status checks now protect main",
		"## Audit",
		"- pinned the toolchain and saw main go green",
		"## Retro",
		"- gate every new repository from the start",
		"1. pin the toolchain in the template repository",
	}, "\n")
	a := ParseRetroArtifact("/tmp/current.md", content)
	want := "merges were not gated on required checks|the toolchain was behind its security release"
	if got := strings.Join(a.RootCauses, "|"); got != want {
		t.Errorf("RootCauses = %q, want %q", got, want)
	}
	if got := strings.Join(a.Remediations, "|"); got != "gate every new repository from the start|pin the toolchain in the template repository" {
		t.Errorf("Remediations = %q, want both Retro items", got)
	}
}

func TestParseRetroArtifactMarkedHeadings(t *testing.T) {
	for _, marks := range [][3]string{{"1. ", "2. ", "3. "}, {"D — ", "E — ", "A — "}} {
		content := strings.Join([]string{
			"# Marked headings",
			"## " + marks[0] + "Definitions",
			"- merges were not gated on required checks",
			"## " + marks[1] + "Enforcement",
			"- required status checks now protect main",
			"## " + marks[2] + "Audit",
			"- pinned the toolchain and saw main go green",
		}, "\n")
		a := ParseRetroArtifact("/tmp/marked.md", content)
		if got := strings.Join(a.RootCauses, "|"); got != "merges were not gated on required checks" {
			t.Errorf("%q: RootCauses = %q, want the Definitions bullet", marks[1], got)
		}
	}
}

// Definitions can list acceptance criteria, which are not causes.
func TestParseRetroArtifactExplicitCauseBeatsDefinitions(t *testing.T) {
	content := strings.Join([]string{
		"# Explicit cause",
		"## Definitions",
		"- main stays green after every merge",
		"**Root cause:** the merge gate never ran on release branches",
		"## Enforcement",
		"none yet",
	}, "\n")
	a := ParseRetroArtifact("/tmp/explicit.md", content)
	if got := strings.Join(a.RootCauses, "|"); got != "the merge gate never ran on release branches" {
		t.Errorf("RootCauses = %q, want only the explicit cause", got)
	}
}

// A subsection stays in its part, and the next sibling or higher heading ends it.
func TestParseRetroArtifactSubsectionsStayInTheirPart(t *testing.T) {
	const cause = "The merge gate never ran on forks"
	const fix = "Pin the toolchain in the runner"
	tests := []struct {
		name, body    string
		causes, fixes []string
	}{
		{"flat", "## Retro\n\n- " + fix + "\n", []string{cause}, []string{fix}},
		{"subsection", "## Retro\n\n### Prevention\n\n- " + fix + "\n", []string{cause}, []string{fix}},
		{"two levels down", "## Retro\n\n### Prevention\n\n#### Runner\n\n- " + fix + "\n", []string{cause}, []string{fix}},
		{"named after another part", "## Retro\n\n### Audit follow-ups\n\n- " + fix + "\n", []string{cause}, []string{fix}},
		{"after a root cause", "## Retro\n\n### Root cause\n\n- A stale runner image was cached\n\n### Prevention\n\n- " + fix + "\n",
			[]string{"A stale runner image was cached"}, []string{fix}},
		{"audit subsection", "## Audit\n\n### Retro of the rollout\n\n- " + fix + "\n", []string{cause}, nil},
		{"parts nested in a wrapper", "## Retrospective\n\n### Audit\n\n- Ran the whole suite twice\n\n### Retro\n\n- " + fix + "\n", []string{cause}, []string{fix}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := ParseRetroArtifact("retro.md", "# Retro: gate\n\n## Definitions\n\n- "+cause+"\n\n"+tt.body+"\n## Notes\n\n- Seen again in another repository\n")
			if !slices.Equal(a.RootCauses, tt.causes) {
				t.Errorf("RootCauses = %q, want %q", a.RootCauses, tt.causes)
			}
			if !slices.Equal(a.Remediations, tt.fixes) {
				t.Errorf("Remediations = %q, want %q", a.Remediations, tt.fixes)
			}
		})
	}
}

// Only a labelled cause, or one under its own heading, outranks Definitions.
func TestParseRetroArtifactRootCauseMentionIsNotALabel(t *testing.T) {
	const broke = "merges were not gated on required checks"
	for _, tc := range []struct{ name, extra, want string }{
		{"mention", "## Retro\n- Add root cause analysis to the incident template", broke},
		{"mention in heading", "## Retro — root cause analysis for next time\n", broke},
		{"empty heading", "### Root cause analysis\n", broke},
		{"heading", "### Root cause\n- the merge gate never ran on release branches", "the merge gate never ran on release branches"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := ParseRetroArtifact("/tmp/mention.md", "# R\n## Definitions\n- "+broke+"\n"+tc.extra+"\n")
			if got := strings.Join(a.RootCauses, "|"); got != tc.want {
				t.Errorf("RootCauses = %q, want %q", got, tc.want)
			}
		})
	}
}

// Criteria say what should be true, so they are never the cause.
func TestParseRetroArtifactCriteriaAreNotCauses(t *testing.T) {
	const rule, broke = "- every change must be tested\n", "- a change reached main untested\n"
	for _, tc := range []struct{ name, definitions, want string }{
		{"criteria heading", "## Definitions — acceptance criteria\n" + rule, ""},
		{"invariants heading", "## Definitions — invariants\n" + rule, ""},
		{"criteria label", "## Definitions\n**Acceptance criteria:**\n" + rule + "**What broke:**\n" + broke, "a change reached main untested"},
		{"criteria subsection", "## Definitions\n" + broke + "### Acceptance criteria\n" + rule, "a change reached main untested"},
		{"defect subsection first", "## Definitions\n### What broke\n" + broke + "### Acceptance criteria\n" + rule, "a change reached main untested"},
		{"defect subsection last", "## Definitions\n### Acceptance criteria\n" + rule + "### What broke\n" + broke, "a change reached main untested"},
		{"defect under a criteria heading", "## Definitions — invariants\n" + rule + "### What broke\n" + broke, "a change reached main untested"},
		{"nested criteria", "## Definitions\n" + broke + "### Acceptance criteria\n#### For merges\n" + rule, "a change reached main untested"},
		{"root cause subsection", "## Definitions\n" + broke + "### Root cause\n- the merge gate never ran\n### Acceptance criteria\n" + rule, "the merge gate never ran"},
		{"numbered root cause", "## Definitions — acceptance criteria\n" + rule + "## Root cause\n1. the merge gate never ran\n", "the merge gate never ran"},
		{"root cause with subsections", "## Definitions\n" + broke + "## Root cause\n### In CI\n- the merge gate never ran\n", "the merge gate never ran"},
		{"root cause in prose", "## Definitions\n" + broke + "## Root cause\nThe merge gate\nnever ran.\n\nMore detail.\n", "The merge gate never ran."},
		{"root cause in the heading", "## Definitions — invariants\n" + rule + "## Root cause: the merge gate never ran\n", "the merge gate never ran"},
		{"cause before the first section", "**Root cause:** the merge gate never ran\n## Definitions\n" + broke, "the merge gate never ran"},
		{"placeholder root cause", "## Definitions\n" + broke + "## Root cause\nTBD\n", "a change reached main untested"},
		{"placeholder with a promise", "## Definitions\n" + broke + "## Root cause\n- TBD after the vendor replies\n", "a change reached main untested"},
		{"placeholder label", "## Definitions\n" + broke + "- **Root cause:** TBD\n", "a change reached main untested"},
		{"two root causes in prose", "## Definitions\n" + broke + "## Root cause\nThe merge gate never ran.\n\nMore detail.\n## Root cause 2\nThe runner image was stale.\n", "The merge gate never ran.|The runner image was stale."},
		{"root causes in adjacent prose", "## Definitions\n" + broke + "## Root cause\nThe merge gate never ran.\n## Root cause 2\nThe runner image was stale.\n", "The merge gate never ran.|The runner image was stale."},
		{"one listed, one in prose", "## Definitions\n" + broke + "## Root cause\n- the merge gate never ran\n\nMore detail.\n## Root cause 2\nThe runner image was stale.\n", "the merge gate never ran|The runner image was stale."},
		{"prose in each subsection", "## Definitions\n" + broke + "## Root cause\n### CI\nThe merge gate never ran.\n### Runner\nThe runner image was stale.\n", "The merge gate never ran.|The runner image was stale."},
		{"empty root cause", "## Definitions\n" + broke + "## Root cause\n", "a change reached main untested"},
		{"colon outside bold", "## Definitions\n**Acceptance criteria**:\n" + rule, ""},
		{"plain label", "## Definitions\nAcceptance criteria:\n" + rule, ""},
		{"labelled item", "## Definitions\n- **Acceptance criteria:** every change is tested\n" + broke, "a change reached main untested"},
		{"labelled cause", "## Definitions — invariants\n" + rule + "**Root cause:** the merge gate never ran\n", "the merge gate never ran"},
		{"violated invariant", "## Definitions — the invariant violated\n" + broke, "a change reached main untested"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := ParseRetroArtifact("/tmp/criteria.md", "# R\n"+tc.definitions+"## Enforcement\nnone yet\n")
			if got := strings.Join(a.RootCauses, "|"); got != tc.want {
				t.Errorf("RootCauses = %q, want %q", got, tc.want)
			}
		})
	}
}

// corpus builds a small set of artifacts where two share a recurring theme
// (review-thread merge stalls) and one is a standalone one-off.
func corpus() []*RetroArtifact {
	return []*RetroArtifact{
		ParseRetroArtifact("/r/a.md", sampleRetro(
			"PR merge stall A", "P1",
			"unresolved gemini review threads blocked the mergeloop from merging",
			"resolve gemini review threads automatically in the mergeloop",
		)),
		ParseRetroArtifact("/r/b.md", sampleRetro(
			"PR merge stall B", "P1",
			"the mergeloop merge attempt blocked on unresolved review threads",
			"add thread resolution step before merge",
		)),
		ParseRetroArtifact("/r/c.md", sampleRetro(
			"Gopls fd leak", "P2",
			"gopls subprocess leaked file descriptors until the host exhausted them",
			"add periodic gopls restart to reclaim descriptors",
		)),
	}
}

func TestSupervisorSynthesizeRecurrenceAndClassification(t *testing.T) {
	report := NewSupervisor().Synthesize(corpus())

	if report.ArtifactCount != 3 {
		t.Fatalf("ArtifactCount = %d, want 3", report.ArtifactCount)
	}
	if len(report.Patterns) == 0 {
		t.Fatal("no patterns synthesized")
	}

	// The two merge-stall retros share keywords (mergeloop, review, threads,
	// merge) and must cluster into one recurring, systemic pattern.
	var mergePattern *SynthesizedPattern
	for i := range report.Patterns {
		p := &report.Patterns[i]
		if strings.Contains(p.Label, "review threads") || strings.Contains(p.Label, "mergeloop") {
			if p.Recurrence >= 2 {
				mergePattern = p
				break
			}
		}
	}
	if mergePattern == nil {
		t.Fatalf("expected a recurring merge-stall pattern; got %+v", report.Patterns)
	}
	if mergePattern.Recurrence != 2 {
		t.Errorf("merge pattern Recurrence = %d, want 2", mergePattern.Recurrence)
	}
	if mergePattern.Classification != ClassSystemic {
		t.Errorf("merge pattern Classification = %q, want systemic", mergePattern.Classification)
	}
	// Remediations from both contributing artifacts should be aggregated.
	if len(mergePattern.Remediations) < 2 {
		t.Errorf("merge pattern Remediations = %v, want >= 2", mergePattern.Remediations)
	}

	// Systemic patterns must sort before one-off patterns.
	seenOneOff := false
	for _, p := range report.Patterns {
		if p.Classification == ClassOneOff {
			seenOneOff = true
		} else if seenOneOff {
			t.Errorf("systemic pattern %q sorted after a one-off pattern", p.Label)
		}
	}
}

func TestClassificationOneOffP2(t *testing.T) {
	// A single P2 retro with a unique root cause is a one-off.
	single := []*RetroArtifact{
		ParseRetroArtifact("/r/solo.md", sampleRetro(
			"Solo flake", "P2",
			"a flaky integration test failed intermittently on macos runners",
			"quarantine the flaky test pending investigation",
		)),
	}
	report := NewSupervisor().Synthesize(single)
	if len(report.Patterns) != 1 {
		t.Fatalf("Patterns = %d, want 1", len(report.Patterns))
	}
	p := report.Patterns[0]
	if p.Recurrence != 1 {
		t.Errorf("Recurrence = %d, want 1", p.Recurrence)
	}
	if p.Classification != ClassOneOff {
		t.Errorf("Classification = %q, want one_off", p.Classification)
	}
}

func TestClassificationP1SingleIsSystemic(t *testing.T) {
	// A single high-severity (P1) retro is treated as systemic despite recurrence 1.
	single := []*RetroArtifact{
		ParseRetroArtifact("/r/p1.md", sampleRetro(
			"Sev one incident", "P1",
			"the overnight supervisor cascade failed and halted all workers",
			"add supervisor failover",
		)),
	}
	report := NewSupervisor().Synthesize(single)
	if len(report.Patterns) != 1 {
		t.Fatalf("Patterns = %d, want 1", len(report.Patterns))
	}
	if report.Patterns[0].Classification != ClassSystemic {
		t.Errorf("Classification = %q, want systemic for P1", report.Patterns[0].Classification)
	}
}

func TestAllFourLensesProduceFindings(t *testing.T) {
	clusters := buildClusters(corpus())
	if len(clusters) == 0 {
		t.Fatal("no clusters built")
	}
	lenses := []LensAnalyzer{
		&rootCauseLens{}, &recurrenceLens{}, &remediationLens{}, &classificationLens{},
	}
	wantLens := map[Lens]bool{
		LensRootCause: true, LensRecurrence: true, LensRemediation: true, LensClassification: true,
	}
	for _, l := range lenses {
		findings := l.Analyze(clusters)
		if len(findings) != len(clusters) {
			t.Errorf("lens %s produced %d findings, want %d", l.Lens(), len(findings), len(clusters))
		}
		if !wantLens[l.Lens()] {
			t.Errorf("unexpected lens %s", l.Lens())
		}
		for _, f := range findings {
			if f.Lens != l.Lens() {
				t.Errorf("finding lens = %s, want %s", f.Lens, l.Lens())
			}
			if f.Pattern == "" {
				t.Errorf("lens %s produced empty pattern key", l.Lens())
			}
		}
	}
}

func TestSynthesizeDeterministic(t *testing.T) {
	c := corpus()
	r1 := NewSupervisor().Synthesize(c)
	r2 := NewSupervisor().Synthesize(c)
	if r1.RenderMarkdown() != r2.RenderMarkdown() {
		t.Error("Synthesize is not deterministic across runs")
	}
}

func TestRenderMarkdownContainsLensSummary(t *testing.T) {
	report := NewSupervisor().Synthesize(corpus())
	md := report.RenderMarkdown()
	for _, want := range []string{
		"# Multi-Lens Retro Synthesis",
		"4 lenses",
		"Classification:",
		"Recurrence:",
		"Recommended remediations:",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("rendered markdown missing %q\n---\n%s", want, md)
		}
	}
}

func TestLoadCorpus(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "one.md"), sampleRetro(
		"First", "P1", "first root cause about the dispatch substrate", "fix one"))
	writeFile(t, filepath.Join(dir, "two.md"), sampleRetro(
		"Second", "P2", "second root cause about the merge pipeline", "fix two"))
	writeFile(t, filepath.Join(dir, "ignore.txt"), "not markdown")

	artifacts, err := LoadCorpus(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(artifacts) != 2 {
		t.Fatalf("LoadCorpus returned %d artifacts, want 2 (txt ignored)", len(artifacts))
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
