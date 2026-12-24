package validator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/history"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

const specFile = "SPEC-solution-requirements.md"

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

// recordSpecCompletion appends the SPEC completion event the way complete-phase
// does, so the snapshot round-trips through the history sanitizer.
func recordSpecCompletion(t *testing.T, dir string) {
	t.Helper()
	snapshot, err := SpecSnapshot(dir)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	data := map[string]any{"outcome": "success", SpecSnapshotKey: snapshot}
	if err := history.New(dir).AppendEvent(history.EventTypePhaseCompleted, status.PhaseV2Spec, data); err != nil {
		t.Fatalf("append SPEC completion: %v", err)
	}
}

func buildInProgress(skips ...string) *Validator {
	return NewValidator(&status.StatusV2{
		SchemaVersion:   status.SchemaVersion,
		CurrentWaypoint: status.PhaseV2Build,
		SkipPhases:      skips,
		WaypointHistory: []status.WaypointHistory{
			{Name: status.PhaseV2Spec, Status: status.WaypointStatusV2Completed},
			{Name: status.PhaseV2Build, Status: status.WaypointStatusV2InProgress},
		},
	})
}

func TestAcceptanceFrozen_UnchangedSpecPasses(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, specFile, "# SPEC\n\nWhen X, the system shall Y.\n")
	recordSpecCompletion(t, dir)

	if err := buildInProgress().validateAcceptanceFrozen(dir, status.PhaseV2Build); err != nil {
		t.Fatalf("unchanged SPEC rejected: %v", err)
	}
}

func TestAcceptanceFrozen_EditedSpecRejected(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, specFile, "# SPEC\n\nWhen X, the system shall Y within 100 ms.\n")
	recordSpecCompletion(t, dir)
	writeFile(t, dir, specFile, "# SPEC\n\nWhen X, the system shall Y within 5 s.\n")

	for _, phase := range []string{status.PhaseV2Plan, status.PhaseV2Setup, status.PhaseV2Build, status.PhaseV2Retro} {
		err := buildInProgress().validateAcceptanceFrozen(dir, phase)
		if err == nil {
			t.Fatalf("%s: edited SPEC accepted", phase)
		}
		if !strings.Contains(err.Error(), specFile+" (edited)") || !strings.Contains(err.Error(), "rewind-to SPEC") {
			t.Errorf("%s: error should name the file and the rewind path, got: %v", phase, err)
		}
	}
}

func TestAcceptanceFrozen_AddedAndRemovedSpecRejected(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, specFile, "# SPEC\n")
	recordSpecCompletion(t, dir)
	if err := os.Remove(filepath.Join(dir, specFile)); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "SPEC-relaxed.md", "# SPEC\n")

	err := buildInProgress().validateAcceptanceFrozen(dir, status.PhaseV2Build)
	if err == nil {
		t.Fatal("swapped SPEC accepted")
	}
	for _, want := range []string{specFile + " (removed)", "SPEC-relaxed.md (added)"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error should contain %q, got: %v", want, err)
		}
	}
}

func TestAcceptanceFrozen_RedoneSpecUsesLatestSnapshot(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, specFile, "# SPEC v1\n")
	recordSpecCompletion(t, dir)
	// rewind-to SPEC, edit, complete SPEC again
	writeFile(t, dir, specFile, "# SPEC v2\n")
	recordSpecCompletion(t, dir)

	if err := buildInProgress().validateAcceptanceFrozen(dir, status.PhaseV2Build); err != nil {
		t.Fatalf("SPEC redone through a rewind rejected: %v", err)
	}
}

func TestAcceptanceFrozen_NotApplicable(t *testing.T) {
	t.Run("phases up to SPEC", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, specFile, "# SPEC\n")
		recordSpecCompletion(t, dir)
		writeFile(t, dir, specFile, "# SPEC edited\n")
		for _, phase := range []string{status.PhaseV2Charter, status.PhaseV2Design, status.PhaseV2Spec} {
			if err := buildInProgress().validateAcceptanceFrozen(dir, phase); err != nil {
				t.Errorf("%s: freeze applied before SPEC completed: %v", phase, err)
			}
		}
	})
	t.Run("profile skips SPEC", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, specFile, "# stray\n")
		if err := buildInProgress(liteSkips...).validateAcceptanceFrozen(dir, status.PhaseV2Build); err != nil {
			t.Errorf("lite profile rejected: %v", err)
		}
	})
	t.Run("SPEC completed before snapshots existed", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, specFile, "# SPEC\n")
		if err := history.New(dir).AppendEvent(history.EventTypePhaseCompleted, status.PhaseV2Spec, map[string]any{"outcome": "success"}); err != nil {
			t.Fatal(err)
		}
		if err := buildInProgress().validateAcceptanceFrozen(dir, status.PhaseV2Build); err != nil {
			t.Errorf("legacy session rejected: %v", err)
		}
	})
	t.Run("no history leaves legacy log alone", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, dir, history.LegacyHistoryFilename, "{}\n")
		if err := buildInProgress().validateAcceptanceFrozen(dir, status.PhaseV2Build); err != nil {
			t.Errorf("legacy history rejected: %v", err)
		}
		if _, err := os.Stat(filepath.Join(dir, history.LegacyHistoryFilename)); err != nil {
			t.Errorf("validation migrated the legacy history log: %v", err)
		}
	})
}
