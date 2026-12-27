package gclog_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/gclog"
	"github.com/vbonnet/dear-agent/pkg/absencealarm"
	"github.com/vbonnet/dear-agent/pkg/recoveryloop"
)

// Exercise the registry, the real writer and the public probe together. A
// successful probe today must not make yesterday's evidence fresh again.
func TestScheduledSweepActivity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	pulses, err := absencealarm.LoadPulseConfig("../../../deploy/absence-alarm/pulses.json")
	if err != nil {
		t.Fatal(err)
	}
	var scheduled absencealarm.Pulse
	for _, job := range recoveryloop.DefaultJobs() {
		if job.Pulse == "" {
			continue
		}
		i := slices.IndexFunc(pulses, func(p absencealarm.Pulse) bool { return p.Name == job.Pulse })
		if i < 0 {
			t.Fatalf("default recovery job %q has no %q activity probe", job.Name, job.Pulse)
		}
		if job.Name == "sandbox-gc" {
			scheduled = pulses[i]
		}
	}
	if scheduled.Name == "" || scheduled.Type != absencealarm.PulseJSONTimestamp {
		t.Fatalf("missing scheduled GC timestamp probe: %+v", scheduled)
	}

	log, err := gclog.NewDefault()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.December, 15, 12, 0, 0, 0, time.UTC)
	probes := absencealarm.Probes{Now: func() time.Time { return now }, ReadFile: os.ReadFile}
	check := func(want absencealarm.Status, when time.Time) {
		t.Helper()
		r := absencealarm.EvaluatePulse(t.Context(), scheduled, probes, "", nil)
		if r.Status != want || (!when.IsZero() && !r.Evidence.Equal(when)) {
			t.Fatalf("status %s, evidence %v, want %s at %v (%s)", r.Status, r.Evidence, want, when, r.Reason)
		}
	}
	check(absencealarm.StatusAbsent, time.Time{})
	success := gclog.Entry{Operation: "sandbox_gc_completed", Source: "launchd-sandbox-gc", Timestamp: now.Add(-time.Hour)}
	if err := log.Log(success); err != nil {
		t.Fatal(err)
	}
	check(absencealarm.StatusPresent, success.Timestamp)
	for label, change := range map[string]func(*gclog.Entry){
		"watchdog": func(e *gclog.Entry) { e.Source = "disk-watchdog" },
		"manual":   func(e *gclog.Entry) { e.Source = "" },
		"reap":     func(e *gclog.Entry) { e.Operation = "sandbox_gc_reap" },
		"dry run":  func(e *gclog.Entry) { e.DryRun = true },
		"failure":  func(e *gclog.Entry) { e.Error = "inventory incomplete" },
		"deletion": func(e *gclog.Entry) { e.Errors = 1 },
		"probe":    func(e *gclog.Entry) { e.ProbeFailures = 1 },
	} {
		t.Run(label, func(t *testing.T) {
			entry := success
			entry.Timestamp = now
			change(&entry)
			if err := log.Log(entry); err != nil {
				t.Fatal(err)
			}
			check(absencealarm.StatusPresent, success.Timestamp)
		})
	}
	now = now.Add(6 * time.Hour)
	check(absencealarm.StatusAbsent, success.Timestamp)
}

func TestExistingDefaultAlarmConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	files := filepath.Join(home, ".config", "dear-agent")
	if err := os.MkdirAll(files, 0o700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(files, "absence-alarm-pulses.json")
	custom := filepath.Join(files, "explicit.json")
	legacy := `{"pulses":[{"name":"other","type":"file_mtime","window":"1h","path":"/fixture"}]}`
	for _, path := range []string{config, custom} {
		if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := absencealarm.LoadPulseConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		want := 1
		if path == config {
			want = 2
		}
		if len(got) != want || got[0].Name != "other" {
			t.Fatalf("unexpected effective pulses for %s: %+v", path, got)
		}
		if data, err := os.ReadFile(path); err != nil || string(data) != legacy {
			t.Fatalf("config on disk changed: %q, %v", data, err)
		}
		if path != config {
			continue
		}
		shipped, err := absencealarm.LoadPulseConfig("../../../deploy/absence-alarm/pulses.json")
		if err != nil || !slices.ContainsFunc(shipped, func(p absencealarm.Pulse) bool {
			return p.Name == "sandbox-gc-tick" && p.Type == got[1].Type && p.Path == got[1].Path && p.Field == got[1].Field && p.Window == got[1].Window
		}) {
			t.Fatalf("existing host and fresh install disagree: %+v, %v", got, err)
		}
		got[1].Window = "2h"
		data, err := json.Marshal(absencealarm.PulseConfig{Pulses: got})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		if existing, err := absencealarm.LoadPulseConfig(path); err != nil || len(existing) != 2 || existing[1].Window != "2h" {
			t.Fatalf("custom pulse overwritten or duplicated: %+v, %v", existing, err)
		}
	}
}
