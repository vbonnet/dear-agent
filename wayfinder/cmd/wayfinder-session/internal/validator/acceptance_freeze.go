package validator

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/vbonnet/dear-agent/pkg/hash"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/history"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// SpecSnapshotKey is the history event data key that holds the SPEC snapshot
// recorded when SPEC completes.
const SpecSnapshotKey = "spec_hashes"

// SpecSnapshot returns the SHA-256 of every SPEC-*.md deliverable in the
// project directory, keyed by file name. It is recorded when SPEC completes so
// later phases can prove the acceptance bar did not move underneath them.
func SpecSnapshot(projectDir string) (map[string]string, error) {
	matches, err := filepath.Glob(filepath.Join(projectDir, status.PhaseV2Spec+"-*.md"))
	if err != nil {
		return nil, fmt.Errorf("find SPEC deliverables: %w", err)
	}
	snapshot := make(map[string]string, len(matches))
	for _, path := range matches {
		sum, err := hash.CalculateFileHash(path)
		if err != nil {
			return nil, fmt.Errorf("hash %s: %w", filepath.Base(path), err)
		}
		snapshot[filepath.Base(path)] = sum
	}
	return snapshot, nil
}

// isAfterSpec reports whether phaseName comes after SPEC in the canonical order.
func isAfterSpec(phaseName string) bool {
	phases := status.AllPhases()
	specIdx := slices.Index(phases, status.PhaseV2Spec)
	phaseIdx := slices.Index(phases, phaseName)
	return specIdx >= 0 && phaseIdx > specIdx
}

// validateAcceptanceFrozen rejects completion of any phase after SPEC when a
// SPEC-*.md deliverable was added, removed, or edited after SPEC completed.
// The acceptance criteria are the check that judges BUILD; a change that can
// rewrite its own check has no check. Moving the bar stays possible, but only
// through `rewind-to SPEC --reason`, which records why and re-snapshots SPEC
// when it completes again.
//
// Sessions that skip SPEC, and sessions whose SPEC completed before snapshots
// were recorded, have nothing to compare and pass.
func (v *Validator) validateAcceptanceFrozen(projectDir, phaseName string) error {
	if !isAfterSpec(phaseName) || v.status.IsPhaseSkipped(status.PhaseV2Spec) {
		return nil
	}
	recorded, ok, err := recordedSpecSnapshot(projectDir)
	if err != nil {
		return NewValidationError(
			"complete "+phaseName,
			fmt.Sprintf("cannot read the SPEC snapshot from %s: %v", history.HistoryFilename, err),
			"Repair the history log, then complete the phase again",
		)
	}
	if !ok {
		return nil
	}
	current, err := SpecSnapshot(projectDir)
	if err != nil {
		return NewValidationError("complete "+phaseName, err.Error(), "Make the SPEC deliverables readable, then complete the phase again")
	}
	if changed := diffSnapshots(recorded, current); len(changed) > 0 {
		return NewValidationError(
			"complete "+phaseName,
			"acceptance criteria changed after SPEC was completed: "+strings.Join(changed, ", "),
			"The SPEC is the bar this work is judged against, so it cannot move during later phases. Either:\n"+
				"  1. Restore the SPEC files to what SPEC completed with, OR\n"+
				"  2. Run 'rewind-to SPEC --reason \"<why the bar must change>\"', update the SPEC, and complete SPEC again",
		)
	}
	return nil
}

// recordedSpecSnapshot returns the snapshot from the most recent SPEC
// completion event. ok is false when no completion carried a snapshot.
func recordedSpecSnapshot(projectDir string) (map[string]string, bool, error) {
	// Only read the canonical log. Reading through History would migrate a
	// legacy log, and validation must not write; legacy logs also predate
	// snapshots, so there is nothing to compare.
	if _, err := os.Stat(filepath.Join(projectDir, history.HistoryFilename)); err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	events, err := history.New(projectDir).GetEventsByPhase(status.PhaseV2Spec)
	if err != nil {
		return nil, false, err
	}
	for _, event := range slices.Backward(events) {
		if event.Type != history.EventTypePhaseCompleted {
			continue
		}
		raw, present := event.Data[SpecSnapshotKey].(map[string]any)
		if !present {
			// The latest SPEC completion predates snapshots; an older
			// snapshot would describe a SPEC that was since redone.
			return nil, false, nil
		}
		snapshot := make(map[string]string, len(raw))
		for name, value := range raw {
			sum, isString := value.(string)
			if !isString {
				return nil, false, fmt.Errorf("SPEC snapshot entry %q is not a hash", name)
			}
			snapshot[name] = sum
		}
		return snapshot, true, nil
	}
	return nil, false, nil
}

// diffSnapshots names every file that was added, removed, or edited.
func diffSnapshots(recorded, current map[string]string) []string {
	var changed []string
	for name, sum := range recorded {
		got, present := current[name]
		switch {
		case !present:
			changed = append(changed, name+" (removed)")
		case got != sum:
			changed = append(changed, name+" (edited)")
		}
	}
	for name := range current {
		if _, present := recorded[name]; !present {
			changed = append(changed, name+" (added)")
		}
	}
	sort.Strings(changed)
	return changed
}
