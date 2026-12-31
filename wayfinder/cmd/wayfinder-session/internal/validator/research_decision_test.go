package validator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// writeResearch copies a valid RESEARCH fixture into a temp project and
// appends extra, such as a decision line.
func writeResearch(t *testing.T, extra string) string {
	t.Helper()
	base, err := os.ReadFile(filepath.Join("testdata", "research-valid-87.md"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, researchDeliverable), append(base, []byte("\n"+extra+"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestResearchCompletion_RequiresDecision(t *testing.T) {
	err := validateResearchCompletion(writeResearch(t, ""), nil)
	if err == nil || !strings.Contains(err.Error(), "no routing decision") {
		t.Fatalf("want missing-decision error, got %v", err)
	}
	if !strings.Contains(err.Error(), "complete RESEARCH") {
		t.Errorf("error should be labelled with the RESEARCH completion, got %v", err)
	}
}

func TestResearchCompletion_AcceptsEachDecision(t *testing.T) {
	forms := map[string]string{
		DecisionReuse:    "Decision: reuse",
		DecisionAdapt:    "**Decision:** adapt",
		DecisionBuild:    "- Decision: Build",
		DecisionRedirect: "## Decision: redirect",
		DecisionDelay:    "**Decision: delay**",
	}
	for want, line := range forms {
		dir := writeResearch(t, line)
		if err := validateResearchCompletion(dir, nil); err != nil {
			t.Errorf("%q rejected: %v", line, err)
		}
		if got, found, _ := readResearchDecision(dir); !found || got != want {
			t.Errorf("%q parsed as %q (found %v), want %q", line, got, found, want)
		}
	}
}

func TestResearchCompletion_RejectsUnknownDecision(t *testing.T) {
	err := validateResearchCompletion(writeResearch(t, "Decision: maybe"), nil)
	if err == nil || !strings.Contains(err.Error(), `unknown RESEARCH decision "maybe"`) {
		t.Fatalf("want unknown-decision error, got %v", err)
	}
}

// TestResearchCompletion_RunsContentChecks pins that RESEARCH content is
// checked when RESEARCH completes, not only when DESIGN starts: a lite
// profile skips DESIGN and used to never check RESEARCH at all.
func TestResearchCompletion_RunsContentChecks(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, researchDeliverable), []byte("# RESEARCH\n\nDecision: build\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := validateResearchCompletion(dir, nil)
	if err == nil || !strings.Contains(err.Error(), "overlap") {
		t.Fatalf("want overlap error on a thin RESEARCH file, got %v", err)
	}
}

func TestResearchRoute_StopsRedirectAndDelay(t *testing.T) {
	for _, decision := range []string{DecisionRedirect, DecisionDelay} {
		dir := writeResearch(t, "Decision: "+decision)
		for _, phase := range []string{status.PhaseV2Design, status.PhaseV2Setup, status.PhaseV2Build} {
			err := validateResearchRoute(dir, phase)
			if err == nil {
				t.Errorf("%s: %s allowed to start", decision, phase)
				continue
			}
			if !strings.Contains(err.Error(), "session end --status") || !strings.Contains(err.Error(), "rewind-to RESEARCH") {
				t.Errorf("%s/%s: remediation should name both ways out, got %v", decision, phase, err)
			}
		}
	}
}

func TestResearchRoute_Continues(t *testing.T) {
	cases := map[string]string{
		"build decision":           writeResearch(t, "Decision: build"),
		"pre-decision deliverable": writeResearch(t, ""),
		"no deliverable":           t.TempDir(),
	}
	for name, dir := range cases {
		if err := validateResearchRoute(dir, status.PhaseV2Design); err != nil {
			t.Errorf("%s: DESIGN blocked: %v", name, err)
		}
	}
	// Phases up to RESEARCH are never routed.
	dir := writeResearch(t, "Decision: delay")
	if err := validateResearchRoute(dir, status.PhaseV2Research); err != nil {
		t.Errorf("RESEARCH itself blocked: %v", err)
	}
}

// TestCanStartPhase_LiteProfileHonoursResearchRoute pins that the route
// check runs through CanStartPhase for a lite session going straight to SETUP.
func TestCanStartPhase_LiteProfileHonoursResearchRoute(t *testing.T) {
	dir := writeResearch(t, "Decision: redirect")
	v := NewValidator(&status.StatusV2{
		SchemaVersion:   status.SchemaVersion,
		CurrentWaypoint: status.PhaseV2Research,
		SkipPhases:      liteSkips,
		WaypointHistory: []status.WaypointHistory{
			{Name: status.PhaseV2Research, Status: status.WaypointStatusV2Completed},
		},
	})
	if err := v.CanStartPhase(status.PhaseV2Setup, dir); err == nil {
		t.Fatal("lite session started SETUP after RESEARCH decided to redirect")
	}
}

func TestResearchRoute_UnreadableOrOversizedDecisionBlocks(t *testing.T) {
	t.Run("oversized", func(t *testing.T) {
		dir := t.TempDir()
		f, err := os.Create(filepath.Join(dir, researchDeliverable))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(maxFileSizeBytes + 1); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		err = validateResearchRoute(dir, status.PhaseV2Setup)
		if err == nil || !strings.Contains(err.Error(), "larger than the 1MB limit") {
			t.Fatalf("want size rejection before reading, got %v", err)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		dir := t.TempDir()
		// A directory in the deliverable's place fails the read for any user.
		if err := os.Mkdir(filepath.Join(dir, researchDeliverable), 0o700); err != nil {
			t.Fatal(err)
		}
		err := validateResearchRoute(dir, status.PhaseV2Setup)
		if err == nil || !strings.Contains(err.Error(), "cannot read the RESEARCH decision") {
			t.Fatalf("want an unreadable decision to block, got %v", err)
		}
	})
}

func TestResearchDecision_QuotedAndConflictingLines(t *testing.T) {
	quoted := writeResearch(t, "> Decision: build\n\nDecision: delay")
	if got, found, err := readResearchDecision(quoted); err != nil || !found || got != DecisionDelay {
		t.Errorf("blockquoted decision was read: got %q (found %v, err %v), want delay", got, found, err)
	}
	if err := validateResearchRoute(quoted, status.PhaseV2Design); err == nil {
		t.Error("a quoted build decision let DESIGN start past this project's delay")
	}

	conflicting := writeResearch(t, "Decision: build\n\nDecision: delay")
	if err := validateResearchCompletion(conflicting, nil); err == nil || !strings.Contains(err.Error(), "conflicting decisions") {
		t.Errorf("want conflicting decisions rejected at completion, got %v", err)
	}
	if err := validateResearchRoute(conflicting, status.PhaseV2Setup); err == nil {
		t.Error("conflicting decisions let SETUP start")
	}
	if _, _, err := readResearchDecision(writeResearch(t, "Decision: build\n\n- Decision: Build")); err != nil {
		t.Errorf("repeating the same decision rejected: %v", err)
	}
}
