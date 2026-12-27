package diskledger

import (
	"testing"
	"time"
)

func TestEachOverBudgetRootNeedsItsOwnReclaimEvidence(t *testing.T) {
	roots := []RootVerdict{{Name: "build", OverBudget: true}, {Name: "lint", OverBudget: true}}
	for _, tc := range []struct {
		name     string
		observed map[string]int64
		want     ReclaimStatus
	}{
		{"no observations", nil, StatusUnknown},
		{"unrelated", map[string]int64{"sandbox": 1500}, StatusUnknown},
		{"one unobserved", map[string]int64{"build": 1200}, StatusUnknown},
		{"invalid", map[string]int64{"build": -1, "lint": 1}, StatusUnknown},
		{"observed idle", map[string]int64{"build": 1200, "lint": 0}, StatusSilentGC},
		{"all working", map[string]int64{"build": 1200, "lint": 1500}, StatusPressure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := CheckReclaimHealth(roots, tc.observed, 24*time.Hour)
			if h.Status != tc.want || len(h.OverBudget) != 2 || !h.Alarming() {
				t.Errorf("health = %+v, want %s and both affected roots", h, tc.want)
			}
		})
	}
}
