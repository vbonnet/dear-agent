package absencealarm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/leanovate/gopter"
	"github.com/leanovate/gopter/gen"
	"github.com/leanovate/gopter/prop"
)

// These properties state the probing rules in SPEC.md for generated ages,
// windows, exit codes, and listings. The examples in pulse_test.go show one
// case of each; these say what holds for every case.

// The clock moves on while a probe runs, so a test can tell which moment a
// result was dated by.
var (
	probeStarted  = time.Date(2026, 8, 31, 6, 0, 0, 0, time.UTC)
	probeFinished = probeStarted.Add(3 * time.Second)
)

// probeClock returns probeStarted until the probe has run.
type probeClock struct{ ran bool }

func (c *probeClock) now() time.Time {
	if c.ran {
		return probeFinished
	}
	return probeStarted
}

// observation is what the host answers when a pulse is probed.
type observation struct {
	at      time.Time // the event's timestamp, for the two dated types
	missing bool
	exit    int
	output  string
	listing string
	err     error
}

func evaluate(p Pulse, o observation) Result {
	clock := &probeClock{}
	return EvaluatePulse(context.Background(), p, Probes{
		Now: clock.now,
		StatMtime: func(string) (time.Time, bool, error) {
			clock.ran = true
			return o.at, !o.missing && o.err == nil, o.err
		},
		ReadFile: func(string) ([]byte, error) {
			clock.ran = true
			if o.missing {
				return nil, &os.PathError{Op: "open", Path: "x", Err: os.ErrNotExist}
			}
			return fmt.Appendf(nil, `{"last":{"run":%q}}`, o.at.Format(time.RFC3339Nano)), o.err
		},
		RunCommand: func(context.Context, []string) (int, string, error) {
			clock.ran = true
			return o.exit, o.output, o.err
		},
	}, o.listing, o.err)
}

func pulseOf(kind PulseType, window time.Duration) Pulse {
	return Pulse{
		Name: "nightly", Type: kind, Expect: "a run every night",
		Path: "/var/run/nightly.json", Field: "last.run", Label: "com.example.nightly",
		Command: []string{"check", "nightly"}, Window: window.String(), window: window,
	}
}

var (
	datedTypes = []PulseType{PulseFileMtime, PulseJSONTimestamp}
	allTypes   = []PulseType{PulseFileMtime, PulseJSONTimestamp, PulseLaunchdLoaded, PulseCommand}
)

func checkProperties(t *testing.T, add func(*gopter.Properties)) {
	t.Helper()
	params := gopter.DefaultTestParameters()
	params.MinSuccessfulTests = 1000
	properties := gopter.NewProperties(params)
	add(properties)
	properties.TestingRun(t)
}

// secondsAround generates durations, often right at the given limits.
func secondsAround(from, to time.Duration, limits ...time.Duration) gopter.Gen {
	gens := []gopter.Gen{gen.Int64Range(int64(from/time.Second), int64(to/time.Second))}
	for _, l := range limits {
		gens = append(gens, gen.Int64Range(int64(l/time.Second)-1, int64(l/time.Second)+1))
	}
	return gen.OneGenOf(gens...).Map(func(s int64) time.Duration { return time.Duration(s) * time.Second })
}

func TestDatedPulseProperties(t *testing.T) {
	const window = 26 * time.Hour
	checkProperties(t, func(ps *gopter.Properties) {
		age := secondsAround(-time.Hour, 72*time.Hour, -clockSkewTolerance, 0, window)
		ps.Property("AA-01 AA-06 AA-26: age alone decides, the same way for both types", prop.ForAll(
			func(age time.Duration) string {
				want := StatusPresent
				if age < -clockSkewTolerance {
					want = StatusUndetermined
				} else if age > window {
					want = StatusAbsent
				}
				at := probeFinished.Add(-age)
				for _, kind := range datedTypes {
					got := evaluate(pulseOf(kind, window), observation{at: at})
					if got.Status != want || !got.Evidence.Equal(at) {
						return fmt.Sprintf("%s: got %+v, want %s dated %s", kind, got, want, at)
					}
				}
				return ""
			}, age))
		ps.Property("a longer window never turns a present pulse absent", prop.ForAll(
			func(age, shorter, more time.Duration) bool {
				for _, kind := range datedTypes {
					o := observation{at: probeFinished.Add(-age)}
					if evaluate(pulseOf(kind, shorter), o).Status == StatusPresent &&
						evaluate(pulseOf(kind, shorter+more), o).Status != StatusPresent {
						return false
					}
				}
				return true
			}, age, secondsAround(time.Second, window), secondsAround(0, window)))
	})
	// A placeholder such as 9999-12-31 is further away than a Duration can hold.
	for _, kind := range datedTypes {
		got := evaluate(pulseOf(kind, window), observation{at: time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)})
		if got.Status != StatusUndetermined || strings.Contains(got.Reason, " -") {
			t.Errorf("AA-06: %s: the year 9999 is %+v", kind, got)
		}
		got = evaluate(pulseOf(kind, window), observation{missing: true})
		if got.Status != StatusAbsent || !strings.Contains(got.Reason, "does not exist") {
			t.Errorf("AA-02 AA-27: %s: a missing file is %+v", kind, got)
		}
	}
}

func TestProbeResultProperties(t *testing.T) {
	checkProperties(t, func(ps *gopter.Properties) {
		ps.Property("AA-05 AA-28: a probe that fails is undetermined, and says why", prop.ForAll(
			func(msg string) string {
				for _, kind := range allTypes {
					got := evaluate(pulseOf(kind, time.Hour), observation{err: errors.New("no " + msg)})
					if got.Status != StatusUndetermined || !strings.Contains(got.Reason, "no "+msg) {
						return fmt.Sprintf("%s: %+v", kind, got)
					}
				}
				return ""
			}, gen.AlphaString()))
		ps.Property("AA-04: a command is present exactly when it exits zero", prop.ForAll(
			func(code int) bool {
				got := evaluate(pulseOf(PulseCommand, time.Hour), observation{exit: code, output: "disk full"})
				if code == 0 {
					return got.Status == StatusPresent
				}
				return got.Status == StatusAbsent && strings.Contains(got.Reason, fmt.Sprintf("exited %d", code)) &&
					strings.Contains(got.Reason, "disk full")
			}, gen.IntRange(-2, 130)))
		ps.Property("AA-03: a launchd job is present exactly when a line names its label", prop.ForAll(
			func(labels []string) bool {
				lines := []string{"PID\tStatus\tLabel"}
				named := false
				for i, l := range labels {
					lines = append(lines, fmt.Sprintf("%d\t0\t%s", i+100, l))
					named = named || l == "com.example.nightly"
				}
				got := evaluate(pulseOf(PulseLaunchdLoaded, time.Hour), observation{listing: strings.Join(lines, "\n")})
				return (got.Status == StatusPresent) == named && (got.Status == StatusAbsent) == !named
			}, gen.SliceOf(gen.OneConstOf("com.example.nightly", "com.example.nightly2", "com.example", "nightly"))))
		ps.Property("AA-09 AA-21: every result is complete", prop.ForAll(
			func(kind int, missing, fails bool, code int) string {
				p := pulseOf(allTypes[kind], time.Hour)
				o := observation{at: probeFinished, missing: missing, exit: code}
				if fails {
					o.err = errors.New("boom")
				}
				got := evaluate(p, o)
				if got.Name != p.Name || got.Expect != p.Expect || got.Window != p.Window ||
					got.Evidence.IsZero() || (got.Reason == "") != (got.Status == StatusPresent) {
					return fmt.Sprintf("%+v", got)
				}
				return ""
			}, gen.IntRange(0, len(allTypes)-1), gen.Bool(), gen.Bool(), gen.IntRange(0, 1)))
	})
}

// AA-09: a result without a timestamp of its own is dated by the probe. For a
// command that is when it returned, because the answer is no older than that.
func TestUndatedResultsAreDatedByTheProbe(t *testing.T) {
	for kind, want := range map[PulseType]time.Time{
		PulseFileMtime: probeStarted, PulseJSONTimestamp: probeStarted,
		PulseLaunchdLoaded: probeStarted, PulseCommand: probeFinished,
	} {
		got := evaluate(pulseOf(kind, time.Hour), observation{err: errors.New("boom")})
		if !got.Evidence.Equal(want) {
			t.Errorf("%s: dated %s, want %s", kind, got.Evidence, want)
		}
	}
}

// AA-19: a pulse is accepted exactly when it has every field its type needs.
func TestValidatePulseProperties(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	needs := map[PulseType]string{
		PulseFileMtime: "path window", PulseJSONTimestamp: "path field window",
		PulseLaunchdLoaded: "label", PulseCommand: "command",
	}
	checkProperties(t, func(ps *gopter.Properties) {
		ps.Property("a field is required exactly when the type needs it", prop.ForAll(
			func(kind int, name, path, field, label, command, window bool) string {
				p := Pulse{Type: allTypes[kind]}
				has := map[string]bool{"path": path, "field": field, "label": label, "command": command, "window": window}
				if name {
					p.Name = "nightly"
				}
				if path {
					p.Path = "~/run.json"
				}
				if field {
					p.Field = "last.run"
				}
				if label {
					p.Label = "com.example.nightly"
				}
				if command {
					p.Command = []string{"~/bin/check", "--all"}
				}
				if window {
					p.Window = "26h"
				}
				complete := name
				for need := range strings.FieldsSeq(needs[p.Type]) {
					complete = complete && has[need]
				}
				err := validatePulse(&p)
				switch {
				case complete != (err == nil):
					return fmt.Sprintf("%s with %v: %v", p.Type, has, err)
				case err != nil && name && !strings.Contains(err.Error(), `"nightly"`):
					return fmt.Sprintf("the error doesn't name the pulse: %v", err)
				}
				return ""
			}, gen.IntRange(0, len(allTypes)-1), gen.Bool(), gen.Bool(), gen.Bool(), gen.Bool(), gen.Bool(), gen.Bool()))
		ps.Property("a window must be a positive duration", prop.ForAll(
			func(w time.Duration, garble bool) bool {
				for _, kind := range datedTypes {
					p := pulseOf(kind, w)
					p.window = 0
					if garble {
						p.Window += "x"
					}
					err := validatePulse(&p)
					if (err == nil) != (w > 0 && !garble) || err == nil && p.window != w {
						return false
					}
				}
				return true
			}, secondsAround(-time.Hour, time.Hour, 0), gen.Bool()))
	})

	for _, kind := range datedTypes {
		p := pulseOf(kind, time.Hour)
		p.Path = "~/run.json"
		if err := validatePulse(&p); err != nil || p.Path != filepath.Join(home, "run.json") {
			t.Errorf("%s: path = %q, err = %v", kind, p.Path, err)
		}
	}
	p := Pulse{Name: "nightly", Type: PulseCommand, Command: []string{"~/bin/check", "~/run.json", "a~/b"}}
	if err := validatePulse(&p); err != nil ||
		strings.Join(p.Command, " ") != home+"/bin/check "+home+"/run.json a~/b" {
		t.Errorf("command = %q, err = %v", p.Command, err)
	}
	if err := validatePulse(&Pulse{Name: "nightly", Type: "cron"}); err == nil {
		t.Error("an unknown type is accepted")
	}
}
