package reqcoverage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const twoReqSpec = `# Spec

**DEMO-01** When a user saves, the system shall persist the record.

**DEMO-02** When a user deletes, the system shall remove the record.
`

func kinds(r Report) map[FindingKind]int {
	out := map[FindingKind]int{}
	for _, f := range r.Findings {
		out[f.Kind]++
	}
	return out
}

func TestCoverageGateMeetsItsOwnRequirements(t *testing.T) {
	report, err := Check("SPEC.md", []string{"../../agm/test/bdd/features/requirement_coverage_gate.feature"})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Passed() {
		t.Fatalf("coverage gate requirements: %v", report.Findings)
	}
}

func TestCheckPassesWhenEveryRequirementHasTaggedScenario(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", twoReqSpec)
	feat := write(t, dir, "demo.feature", `Feature: Demo
  @DEMO-01
  Scenario: Save
    When a user saves
    Then the record is persisted

  Scenario Outline: Delete
    When a user deletes <n>
    Then the record is removed

    @DEMO-02
    Examples:
      | n |
      | 1 |
`)
	r, err := Check(spec, []string{feat})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Passed() {
		t.Fatalf("expected pass, got %v", r.Findings)
	}
	if r.Requirements != 2 || len(r.Covered) != 2 {
		t.Fatalf("expected 2 covered requirements, got %d of %d", len(r.Covered), r.Requirements)
	}
}

func TestCheckReportsUncoveredRequirement(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", twoReqSpec)
	feat := write(t, dir, "demo.feature", "Feature: Demo\n  @DEMO-01\n  Scenario: Save\n    Then ok\n")
	r, err := Check(spec, []string{feat})
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(r)[KindUncovered]; got != 1 || r.Findings[0].ID != "DEMO-02" {
		t.Fatalf("expected DEMO-02 uncovered, got %v", r.Findings)
	}
}

func TestCheckIgnoresFeatureAndRuleLevelTags(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", twoReqSpec)
	feat := write(t, dir, "demo.feature", `@DEMO-01
Feature: Demo
  @DEMO-02
  Rule: Deletes
    Scenario: Delete
      Then ok
`)
	r, err := Check(spec, []string{feat})
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(r)[KindUncovered]; got != 2 {
		t.Fatalf("blanket tags must not cover requirements, got %v", r.Findings)
	}
}

func TestCheckCountsScenariosInsideRules(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", "**DEMO-01** When a user saves, the system shall persist the record.\n")
	feat := write(t, dir, "demo.feature", "Feature: Demo\n  Rule: Saves\n    @DEMO-01\n    Scenario: Save\n      Then ok\n")
	r, err := Check(spec, []string{feat})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Passed() {
		t.Fatalf("expected pass, got %v", r.Findings)
	}
}

func TestCheckReportsMissingAndDuplicateIDs(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", `**DEMO-01** When a user saves, the system shall persist the record.

When a user exports, the system shall write a file.

**DEMO-01** When a user deletes, the system shall remove the record.
`)
	feat := write(t, dir, "demo.feature", "Feature: Demo\n  @DEMO-01\n  Scenario: Save\n    Then ok\n")
	r, err := Check(spec, []string{feat})
	if err != nil {
		t.Fatal(err)
	}
	k := kinds(r)
	if k[KindMissingID] != 1 || k[KindDuplicateID] != 1 {
		t.Fatalf("expected one missing and one duplicate ID, got %v", r.Findings)
	}
}

func TestCheckReportsUnknownTagWithKnownPrefixOnly(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", "**DEMO-01** When a user saves, the system shall persist the record.\n")
	feat := write(t, dir, "demo.feature", `Feature: Demo
  @DEMO-01 @DEMO-09 @OTHER-03
  Scenario: Save
    Then ok
`)
	r, err := Check(spec, []string{feat})
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(r); got[KindUnknownTag] != 1 || len(r.Findings) != 1 || r.Findings[0].ID != "DEMO-09" {
		t.Fatalf("expected only DEMO-09 flagged, got %v", r.Findings)
	}
}

func TestRowlessOutlinesStillReportStaleAndEmptyDeclarations(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", twoReqSpec)
	feature := write(t, dir, "demo.feature", `Feature: Demo
  @DEMO-01 @DEMO-02
  Scenario: Both
    Then the record changes

  @DEMO-09 @OTHER-03
  Scenario Outline: Missing rows
    Then save <record>
    @DEMO-10
    Examples:
      | record |

  @DEMO-01
  Scenario Outline: Empty
`)
	report, err := Check(spec, []string{feature})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]FindingKind{}
	for _, f := range report.Findings {
		got[f.ID] = f.Kind
	}
	if report.Passed() || len(report.Findings) != 3 || got["DEMO-09"] != KindUnknownTag ||
		got["DEMO-10"] != KindUnknownTag || got["DEMO-01"] != KindEmptyScenario {
		t.Fatalf("runnable coverage must not hide invalid declarations: %v", report.Findings)
	}
	if len(report.Covered["DEMO-01"]) != 1 || len(report.Covered["DEMO-02"]) != 1 {
		t.Fatalf("only the runnable scenario covers these requirements: %v", report.Covered)
	}
}

func TestCheckRejectsEmptyScenario(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", "**DEMO-01** When a user saves, the system shall persist the record.\n")
	feat := write(t, dir, "demo.feature", "Feature: Demo\n  @DEMO-01\n  Scenario: Save\n")
	r, err := Check(spec, []string{feat})
	if err != nil {
		t.Fatal(err)
	}
	k := kinds(r)
	if k[KindEmptyScenario] != 1 || k[KindUncovered] != 1 {
		t.Fatalf("an empty scenario must not cover, got %v", r.Findings)
	}
}

func TestCoverageRejectsUnreadableInputsEvenWithoutRequirements(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", "# No requirements yet\n")
	oversized := strings.Repeat(" ", maxFileBytes+1)
	for _, content := range []string{"Scenario: outside any feature\n", oversized} {
		feature := write(t, dir, "demo.feature", content)
		if _, err := Check(spec, []string{feature}); err == nil {
			t.Errorf("invalid feature (%d bytes) masked by empty SPEC", len(content))
		}
	}
	for _, name := range []string{ConfigFile, "SPEC.md", "demo.feature"} {
		write(t, dir, ConfigFile, "features: [demo.feature]\n")
		write(t, dir, "SPEC.md", twoReqSpec)
		write(t, dir, "demo.feature", "Feature: Demo\n")
		write(t, dir, name, oversized)
		if _, _, err := CheckProject(dir, "SPEC.md"); err == nil || !strings.Contains(err.Error(), "read limit") {
			t.Errorf("expected a size error for %s, got %v", name, err)
		}
	}
}

func TestOutlineTagsNeedAnExecutableExample(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", twoReqSpec)
	feature := write(t, dir, "demo.feature", `Feature: Demo
  @DEMO-01
  Scenario Outline: Save
    Then save <record>
    Examples:
      | record |
  @DEMO-02
  Scenario Outline: Delete
    Then delete <record>
`)
	report, err := Check(spec, []string{feature})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Covered) != 0 || kinds(report)[KindUncovered] != 2 {
		t.Fatalf("no example row can run, got coverage %v and findings %v", report.Covered, report.Findings)
	}
}

func TestEmptyExamplesDoNotCoverRequirements(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", twoReqSpec)
	feature := write(t, dir, "demo.feature", `Feature: Demo
  Scenario Outline: Save or delete
    Then <operation> succeeds
    @DEMO-01
    Examples:
      | operation |
      | save      |
    @DEMO-02
    Examples:
      | operation |
`)
	report, err := Check(spec, []string{feature})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Covered["DEMO-01"]) != 1 || len(report.Covered["DEMO-02"]) != 0 || kinds(report)[KindUncovered] != 1 {
		t.Fatalf("only the row with a value can run, got coverage %v and findings %v", report.Covered, report.Findings)
	}
}

func TestCheckProjectReportsBrokenConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink("missing.yml", filepath.Join(dir, ConfigFile)); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	if _, _, err := CheckProject(dir, "SPEC.md"); err == nil || errors.Is(err, ErrNotConfigured) {
		t.Fatalf("a broken opt-in must fail the gate, got %v", err)
	}
}

func TestCheckReportsSpecWithoutRequirements(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", "# Nothing here\n")
	r, err := Check(spec, nil)
	if err != nil {
		t.Fatal(err)
	}
	if kinds(r)[KindNoRequirements] != 1 {
		t.Fatalf("expected no-requirements finding, got %v", r.Findings)
	}
}

func TestCheckErrorsOnUnparseableFeature(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", twoReqSpec)
	feat := write(t, dir, "bad.feature", "Scenario: outside any feature\n")
	if _, err := Check(spec, []string{feat}); err == nil {
		t.Fatal("expected a parse error")
	}
}

func TestLoadConfigAndResolveFeatures(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "features/a.feature", "Feature: A\n")
	write(t, dir, "features/b.feature", "Feature: B\n")
	write(t, dir, "features/notes.md", "x")
	cfgPath := write(t, dir, ".bddcoverage.yml", "features:\n  - features/*\n  - features/a.feature\n")

	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ResolveFeatures(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 unique feature files, got %v", got)
	}
}

func TestResolveFeaturesRejectsPatternWithNoMatch(t *testing.T) {
	if _, err := ResolveFeatures(t.TempDir(), Config{Features: []string{"missing/*.feature"}}); err == nil {
		t.Fatal("expected an error for a pattern that matches nothing")
	}
}

func TestLoadConfigRejectsUnknownFieldsAndEmptyList(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"unknown.yml":  "feature: x\n",
		"empty.yml":    "features: []\n",
		"multiple.yml": "features: [a.feature]\n---\nunknown: ignored\n",
	} {
		if _, err := LoadConfig(write(t, dir, name, body)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestCheckProjectWithoutConfigIsNotConfigured(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "SPEC.md", twoReqSpec)
	if _, _, err := CheckProject(dir, "SPEC.md"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("expected ErrNotConfigured, got %v", err)
	}
}

func TestCheckProjectResolvesFeaturesFromProjectDir(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "SPEC.md", twoReqSpec)
	write(t, dir, "bdd/demo.feature", "Feature: Demo\n  @DEMO-01 @DEMO-02\n  Scenario: Both\n    Then ok\n")
	write(t, dir, ConfigFile, "features:\n  - bdd/*.feature\n")
	r, features, err := CheckProject(dir, "SPEC.md")
	if err != nil {
		t.Fatal(err)
	}
	if !r.Passed() || len(features) != 1 {
		t.Fatalf("expected a passing check over one feature, got %v %v", r.Findings, features)
	}
}

func TestCheckMatchesIdentifiersWithoutHyphen(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", `# Spec

**REQ1** When a user saves, the system shall persist the record.

**REQ2** When a user deletes, the system shall remove the record.
`)
	feat := write(t, dir, "demo.feature", `Feature: Demo
  @REQ1 @REQ3
  Scenario: Save
    When a user saves
    Then the record is persisted
`)
	r, err := Check(spec, []string{feat})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Covered["REQ1"]) != 1 {
		t.Fatalf("expected REQ1 covered, got %v (findings %v)", r.Covered, r.Findings)
	}
	k := kinds(r)
	if k[KindUncovered] != 1 || k[KindUnknownTag] != 1 || len(r.Findings) != 2 {
		t.Fatalf("expected REQ2 uncovered and REQ3 unknown, got %v", r.Findings)
	}
}

func TestCheckCountsOnlyExamplesBlocksWithRows(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", twoReqSpec)
	feat := write(t, dir, "demo.feature", `Feature: Demo
  Scenario Outline: Save and delete
    When a user changes <n>
    Then the record changes

    @DEMO-01
    Examples: with rows
      | n |
      | 1 |

    @DEMO-02
    Examples: without rows
      | n |
`)
	r, err := Check(spec, []string{feat})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Covered["DEMO-01"]) != 1 || len(r.Covered["DEMO-02"]) != 0 {
		t.Fatalf("expected only DEMO-01 covered, got %v", r.Covered)
	}
	if k := kinds(r); k[KindUncovered] != 1 || len(r.Findings) != 1 {
		t.Fatalf("expected DEMO-02 uncovered only, got %v", r.Findings)
	}
}

func TestCheckRejectsOutlineWithNoExampleRows(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", twoReqSpec)
	feat := write(t, dir, "demo.feature", `Feature: Demo
  @DEMO-01 @DEMO-02
  Scenario Outline: Change
    When a user changes <n>
    Then the record changes

    Examples:
      | n |
`)
	r, err := Check(spec, []string{feat})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Covered) != 0 {
		t.Fatalf("expected no coverage, got %v", r.Covered)
	}
	if k := kinds(r); k[KindEmptyScenario] != 1 || k[KindUncovered] != 2 {
		t.Fatalf("expected one empty-scenario and two uncovered findings, got %v", r.Findings)
	}
}

func TestCheckKeepsMetadataTagsApartFromHyphenatedIDs(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", `# Spec

**P-1** When a user saves, the system shall persist the record.
`)
	feat := write(t, dir, "demo.feature", `Feature: Demo
  @P-1 @P1 @P2
  Scenario: Save
    When a user saves
    Then the record is persisted
`)
	r, err := Check(spec, []string{feat})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Passed() {
		t.Fatalf("expected @P1 and @P2 to be treated as metadata, got %v", r.Findings)
	}
}

func TestCheckStillFlagsStaleTagInSameIDStyle(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", `# Spec

**P-1** When a user saves, the system shall persist the record.

**REQ1** When a user deletes, the system shall remove the record.
`)
	feat := write(t, dir, "demo.feature", `Feature: Demo
  @P-1 @REQ1 @P-7 @REQ9 @REQ-9
  Scenario: Save
    When a user saves
    Then the record is persisted
`)
	r, err := Check(spec, []string{feat})
	if err != nil {
		t.Fatal(err)
	}
	var stale []string
	for _, f := range r.Findings {
		if f.Kind == KindUnknownTag {
			stale = append(stale, f.ID)
		}
	}
	if len(stale) != 2 || stale[0] != "P-7" || stale[1] != "REQ9" || len(r.Findings) != 2 {
		t.Fatalf("expected stale P-7 and REQ9 only, got %v", r.Findings)
	}
}

func TestCheckProjectRejectsDanglingConfigLink(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "SPEC-solution-requirements.md", twoReqSpec)
	if err := os.Symlink(filepath.Join(dir, "missing.yml"), filepath.Join(dir, ConfigFile)); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if _, _, err := CheckProject(dir, "SPEC-solution-requirements.md"); err == nil || errors.Is(err, ErrNotConfigured) {
		t.Fatalf("expected an error for a dangling %s, got %v", ConfigFile, err)
	}
}

func TestCheckProjectRejectsMisspelledConfigName(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "SPEC-solution-requirements.md", twoReqSpec)
	write(t, dir, ".bddcoverage.yaml", "features:\n  - demo.feature\n")
	_, _, err := CheckProject(dir, "SPEC-solution-requirements.md")
	if err == nil || errors.Is(err, ErrNotConfigured) {
		t.Fatalf("expected .bddcoverage.yaml to be rejected rather than ignored, got %v", err)
	}
}

func TestCheckProjectHonorsEARSRequirementKeyword(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "SPEC-solution-requirements.md", "**REQ-1** The system must persist all state.\n")
	write(t, dir, ".earslint.yml", "requirement_keyword: must\npatterns:\n  - name: ubiquitous\n    description: always\n    regex: '(?i)^(?:[A-Z][A-Z0-9-]*\\d+\\s+)?the\\s+.+\\s+must\\s+.+'\n")
	write(t, dir, "demo.feature", "Feature: Demo\n  @REQ-1\n  Scenario: Persist\n    Then state is persisted\n")
	write(t, dir, ConfigFile, "features:\n  - demo.feature\n")
	r, _, err := CheckProject(dir, "SPEC-solution-requirements.md")
	if err != nil {
		t.Fatal(err)
	}
	if !r.Passed() || len(r.Covered["REQ-1"]) != 1 {
		t.Fatalf("expected REQ-1 covered under requirement_keyword must, got %v", r.Findings)
	}
}

func TestLoadConfigRejectsTrailingDocuments(t *testing.T) {
	dir := t.TempDir()
	path := write(t, dir, ConfigFile, "features:\n  - demo.feature\n---\nfeaturez: [oops\n")
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("expected a second YAML document to be rejected")
	}
}

func TestCheckRejectsOutlineWithoutExamplesBlock(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", twoReqSpec)
	feat := write(t, dir, "demo.feature", `Feature: Demo
  @DEMO-01
  Scenario Outline: Save
    When a user saves <n>
    Then the record is persisted

  @DEMO-02
  Scenario Template: Delete
    When a user deletes <n>
    Then the record is removed

  @DEMO-01
  Scenario: Literal brackets
    Then the output shows <html>
`)
	r, err := Check(spec, []string{feat})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Covered["DEMO-02"]) != 0 || len(r.Covered["DEMO-01"]) != 1 {
		t.Fatalf("expected only the plain scenario to count, got %v", r.Covered)
	}
	if k := kinds(r); k[KindEmptyScenario] != 2 || k[KindUncovered] != 1 || len(r.Findings) != 3 {
		t.Fatalf("expected two empty-scenario findings and DEMO-02 uncovered, got %v", r.Findings)
	}
}

func TestCheckRejectsLocalizedOutlineWithoutExamples(t *testing.T) {
	dir := t.TempDir()
	spec := write(t, dir, "SPEC.md", twoReqSpec)
	feat := write(t, dir, "demo.feature", `# language: fr
Fonctionnalité: Démo
  @DEMO-01
  Plan du scénario: Enregistrer
    Quand un utilisateur enregistre <n>
    Alors la fiche est conservée

  @DEMO-02
  Scénario: Supprimer
    Quand un utilisateur supprime
    Alors la fiche disparaît
`)
	r, err := Check(spec, []string{feat})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Covered["DEMO-01"]) != 0 || len(r.Covered["DEMO-02"]) != 1 {
		t.Fatalf("expected only the plain French scenario to count, got %v", r.Covered)
	}
}

func TestCheckProjectBoundsEARSConfigSize(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "SPEC-solution-requirements.md", "**REQ-1** The system must persist all state.\n")
	write(t, dir, ".earslint.yml", "requirement_keyword: must\n#"+strings.Repeat("x", maxFileBytes)+"\n")
	write(t, dir, "demo.feature", "Feature: Demo\n  @REQ-1\n  Scenario: Persist\n    Then state is persisted\n")
	write(t, dir, ConfigFile, "features:\n  - demo.feature\n")
	_, _, err := CheckProject(dir, "SPEC-solution-requirements.md")
	if err == nil || !strings.Contains(err.Error(), "read limit") {
		t.Fatalf("expected an oversized .earslint.yml to hit the read limit, got %v", err)
	}
}

// Only the configured entry is a pattern. A project directory named project[1]
// must not take its coverage from project1 beside it.
func TestFeatureGlobUsesLiteralProjectPath(t *testing.T) {
	root := t.TempDir()
	d := filepath.Join(root, "project[1]")
	write(t, d, ConfigFile, "features: ['*.feature']\n")
	write(t, d, "SPEC.md", twoReqSpec)
	write(t, d, "a.feature", "Feature: No coverage\n")
	write(t, root, "project1/a.feature", "Feature: Other\n  @DEMO-01 @DEMO-02\n  Scenario: Both\n    Then ok\n")
	r, paths, err := CheckProject(d, "SPEC.md")
	if err != nil || r.Passed() || kinds(r)[KindUncovered] != 2 {
		t.Fatalf("checked %v: %+v %v", paths, r, err)
	}
}
