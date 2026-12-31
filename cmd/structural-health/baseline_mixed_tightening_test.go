package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestUpdateBaselineFileCombinesBudgetReductionsAndResolvedFindings(t *testing.T) {
	const (
		oldBudget = "pkg/big.go (1300 lines)"
		newBudget = "pkg/big.go (1200 lines)"
		fixed     = "pkg/fixed.go (1100 lines)"
	)
	for _, tc := range []struct {
		name    string
		current []string
		added   []string
		removed []string
		denied  bool
	}{
		{name: "tightening only", current: []string{newBudget, fixed}, added: []string{newBudget}, removed: []string{oldBudget}},
		{name: "removal only", current: []string{oldBudget}, removed: []string{fixed}},
		{name: "tightening and removal", current: []string{newBudget}, added: []string{newBudget}, removed: []string{oldBudget, fixed}},
		{name: "new path", current: []string{newBudget, "pkg/new.go (1100 lines)"}, denied: true},
		{name: "same-path budget growth", current: []string{"pkg/big.go (1400 lines)"}, denied: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "baseline.json")
			prior := validV2Baseline(keySet(map[string][]string{"file-size": {oldBudget, fixed}}))
			before := mustMarshalBaseline(t, prior)
			if err := os.WriteFile(path, before, 0o644); err != nil {
				t.Fatal(err)
			}
			current := findingSet(map[string][]string{"file-size": tc.current})

			plan, err := updateBaselineFile(path, current, updateRequest{})
			if tc.denied {
				if err == nil || !strings.Contains(err.Error(), "require --accept-new") {
					t.Fatalf("risk-increasing update = %v, want explicit admission requirement", err)
				}
				after, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(after, before) {
					t.Fatalf("rejected update changed baseline: %v", err)
				}
				return
			}
			if err != nil || !plan.Write {
				t.Fatalf("ordinary tightening and removal did not write: %v", err)
			}
			result, err := readBaseline(path)
			if err != nil {
				t.Fatalf("read persisted tightening: %v", err)
			}
			if got := result.Findings["file-size"]; !slices.Equal(got, tc.current) {
				t.Errorf("stored budgets = %v, want %v", got, tc.current)
			}
			if len(result.Transitions) != len(prior.Transitions)+1 {
				t.Fatalf("history length = %d, want %d", len(result.Transitions), len(prior.Transitions)+1)
			}
			last := result.Transitions[len(result.Transitions)-1]
			if !slices.Equal(last.Added["file-size"], tc.added) ||
				!slices.Equal(last.Removed["file-size"], tc.removed) ||
				last.Reason != "" || last.Reference != "" {
				t.Errorf("stored transition = %+v, want added %v, removed %v, and no admission metadata", last, tc.added, tc.removed)
			}
		})
	}
}
