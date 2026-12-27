package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/pkg/absencealarm"
	"github.com/vbonnet/dear-agent/pkg/diskledger"
)

func TestHeartbeatConsumerRequiresSuccessfulVerdict(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	pulses, err := absencealarm.LoadPulseConfig("testdata/absence-alarm.json")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".local/state/dear-agent/disk-ledger.heartbeat.json")
	for _, pulse := range pulses {
		if pulse.Name != "disk-ledger-heartbeat" {
			continue
		}
		if pulse.Path != path {
			t.Fatalf("unexpected heartbeat path %q", pulse.Path)
		}
		missing := absencealarm.EvaluatePulse(t.Context(), pulse, absencealarm.DefaultProbes(), "", nil)
		if missing.Status == absencealarm.StatusPresent {
			t.Fatal("a missing heartbeat was accepted")
		}
		for _, tc := range []struct {
			name   string
			status diskledger.ReclaimStatus
			exit   int
			age    time.Duration
		}{
			{"healthy", diskledger.StatusOK, 0, 0},
			{"unknown", diskledger.StatusUnknown, 1, 0},
			{"collector down", diskledger.StatusSilentGC, 2, 0},
			{"dead owner", diskledger.StatusOK, 1, 0},
			{"recovered", diskledger.StatusOK, 0, 0},
			{"stalled", diskledger.StatusOK, 0, 2 * time.Hour},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rep := report{At: time.Now().Add(-tc.age), Exit: tc.exit, Health: diskledger.ReclaimHealth{Status: tc.status}}
				if tc.name == "dead owner" {
					rep.Leaks = []diskledger.Record{{RunID: "one", LeakedBytes: 4096}}
				}
				if err := writeHeartbeat(path, rep); err != nil {
					t.Fatal(err)
				}
				result := absencealarm.EvaluatePulse(t.Context(), pulse, absencealarm.DefaultProbes(), "", nil)
				wantAlarm := tc.exit != 0 || tc.age > time.Hour
				if (result.Status != absencealarm.StatusPresent) != wantAlarm {
					t.Errorf("expected alarm=%t, got %s (%s)", wantAlarm, result.Status, result.Reason)
				}
			})
		}
		return
	}
	t.Fatal("missing disk-ledger pulse in the consumer fixture")
}
