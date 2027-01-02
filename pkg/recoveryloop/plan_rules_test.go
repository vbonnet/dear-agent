package recoveryloop

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/pkg/absencealarm"
)

// These tests state the planning rules in SPEC.md as properties and check each
// one in every combination of the observations PlanJob depends on. A rule that
// holds only for the example someone thought of fails here.

var planNow = time.Date(2026, 9, 5, 8, 0, 0, 0, time.UTC)

// situation is one combination of observations about a job.
type situation struct {
	snooze        string // "", "expired", or the identity an active snooze names
	binaryMissing bool
	installable   bool
	launchd       string // "unmanaged", "unloaded", or "loaded"
	exit          int
	running       bool
	pulse         string
	structural    bool
	fact          string // a key of planFacts
	source        PulseSourceStatus
}

const (
	planName  = "myjob"
	planLabel = "com.example.myjob"
	planPulse = "myjob-pulse"
)

var planFacts = map[string]PulseFact{
	"unobserved":   {},
	"present":      {Known: true, Status: absencealarm.StatusPresent, Evidence: planNow.Add(-time.Minute)},
	"undated":      {Known: true, Status: absencealarm.StatusPresent},
	"future":       {Known: true, Status: absencealarm.StatusPresent, Evidence: planNow.Add(time.Hour)},
	"snoozed":      {Known: true, Status: absencealarm.StatusSnoozed, Evidence: planNow.Add(-time.Minute)},
	"absent":       {Known: true, Status: absencealarm.StatusAbsent, Since: planNow.Add(-3 * time.Hour)},
	"undetermined": {Known: true, Status: absencealarm.StatusUndetermined},
}

// eachSituation calls check with every combination.
func eachSituation(check func(situation)) {
	bools := []bool{false, true}
	sources := []PulseSourceStatus{PulseSourceUnavailable, PulseSourceFresh, PulseSourceMissing, PulseSourceStale}
	var s situation
	for _, s.snooze = range []string{"", "expired", planName, planPulse, planLabel} {
		for _, s.binaryMissing = range bools {
			for _, s.installable = range bools {
				for _, s.launchd = range []string{"unmanaged", "unloaded", "loaded"} {
					for _, s.exit = range []int{0, 1, 78, -9} {
						for _, s.running = range bools {
							for _, s.pulse = range []string{"", planPulse, AbsenceAlarmHeartbeatPulse} {
								for _, s.structural = range bools {
									for s.fact = range planFacts {
										for _, s.source = range sources {
											check(s)
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
}

type plan struct {
	action ActionType
	status RecoveryStatus
	reason string
}

func (s situation) plan() plan {
	job := Job{Name: planName, BinaryPath: "/bin/myjob", Pulse: s.pulse, PulseIsStructural: s.structural}
	if s.installable {
		job.InstallCmd = []string{"go", "install", "./cmd/myjob"}
	}
	loaded := map[string]LaunchdJobInfo{"com.example.other": {Loaded: true}}
	if s.launchd != "unmanaged" {
		job.LaunchdLabel = planLabel
	}
	if s.launchd == "loaded" {
		info := LaunchdJobInfo{Loaded: true, Label: planLabel, Status: s.exit}
		if s.running {
			info.PID = 1234
		}
		loaded[planLabel] = info
	}
	snoozes := map[string]absencealarm.Snooze{}
	switch s.snooze {
	case "":
	case "expired":
		snoozes[planName] = absencealarm.Snooze{Until: planNow.Add(-time.Minute), Reason: "maintenance"}
	default:
		snoozes[s.snooze] = absencealarm.Snooze{Until: planNow.Add(time.Hour), Reason: "maintenance"}
	}
	truth := PulseTruth{}
	if s.pulse != "" {
		truth[s.pulse] = planFacts[s.fact]
	}
	host := HostOps{FileExists: func(string) bool { return !s.binaryMissing }}
	action, status, reason := PlanJob(job, snoozes, truth, s.source, loaded, host, planNow)
	return plan{action, status, reason}
}

// snoozed reports whether an active snooze names this job by an identity that
// it has.
func (s situation) snoozed() bool {
	switch s.snooze {
	case planName:
		return true
	case planPulse:
		return s.pulse == planPulse
	case planLabel:
		return s.launchd != "unmanaged"
	}
	return false
}

// structurallySound reports whether nothing that RL-01 to RL-03 covers is wrong
// with a loaded job that isn't snoozed.
func (s situation) structurallySound() bool {
	return !s.snoozed() && (!s.binaryMissing || !s.installable) &&
		s.launchd == "loaded" && s.exit != 78 && s.exit != -9
}

// planRule is one property. It returns "" when the rule holds or doesn't apply.
type planRule func(situation, plan) string

func wantAction(want ActionType, got plan) string {
	if got.action != want {
		return fmt.Sprintf("want action %s", want)
	}
	return ""
}

var planRules = map[string]planRule{
	"RL-05 RL-22 only an active snooze silences a job": func(s situation, got plan) string {
		if s.snoozed() != (got.status == StatusSnoozed) {
			return fmt.Sprintf("snoozed = %t", s.snoozed())
		}
		if s.snoozed() && !strings.Contains(got.reason, "maintenance") {
			return "the reason doesn't say why it's snoozed"
		}
		return ""
	},
	"RL-25 a plan acts exactly when the job is unhealthy": func(_ situation, got plan) string {
		switch got.status {
		case StatusHealthy, StatusSnoozed:
			return wantAction(ActionNone, got)
		case StatusUnhealthy:
			if got.action == ActionNone {
				return "unhealthy without an action"
			}
			return ""
		default:
			return "a status that planning must never return"
		}
	},
	"RL-01 reinstall exactly when the binary is missing and can be installed": func(s situation, got plan) string {
		want := !s.snoozed() && s.binaryMissing && s.installable
		if want != (got.action == ActionReinstall) {
			return fmt.Sprintf("reinstall = %t", !want)
		}
		return ""
	},
	"RL-02 RL-03 bootstrap exactly when launchd can't run the job": func(s situation, got plan) string {
		broken := s.launchd == "unloaded" || s.launchd == "loaded" && (s.exit == 78 || s.exit == -9)
		want := !s.snoozed() && broken && got.action != ActionReinstall
		if want != (got.action == ActionBootstrap) {
			return fmt.Sprintf("bootstrap = %t", !want)
		}
		return ""
	},
	"RL-54 a dead pulse source restarts its owner": func(s situation, got plan) string {
		if s.structurallySound() && s.pulse == AbsenceAlarmHeartbeatPulse && s.source.RequiresRecovery() {
			return wantAction(ActionKickstart, got)
		}
		return ""
	},
	"RL-54 the pulse source says nothing about any other job": func(s situation, got plan) string {
		if s.pulse == AbsenceAlarmHeartbeatPulse && s.source.RequiresRecovery() {
			return ""
		}
		s.source = PulseSourceFresh
		return samePlan(s, got)
	},
	"RL-04 an alarming activity pulse restarts the job": func(s situation, got plan) string {
		if s.structurallySound() && s.pulse != "" && !s.structural && (s.fact == "absent" || s.fact == "undetermined") {
			return wantAction(ActionKickstart, got)
		}
		return ""
	},
	"RL-24 a current activity pulse outranks the exit status": func(s situation, got plan) string {
		sourceDead := s.pulse == AbsenceAlarmHeartbeatPulse && s.source.RequiresRecovery()
		if s.structurallySound() && s.pulse != "" && !s.structural && s.fact == "present" && !sourceDead {
			return wantAction(ActionNone, got)
		}
		return ""
	},
	"RL-33 RL-47 a pulse that proves nothing counts as unobserved": func(s situation, got plan) string {
		if s.fact == "undated" || s.fact == "future" || s.fact == "snoozed" {
			s.fact = "unobserved"
			return samePlan(s, got)
		}
		return ""
	},
	"RL-43 RL-52 a structural pulse changes nothing": func(s situation, got plan) string {
		if s.structural {
			s.fact = "unobserved"
			return samePlan(s, got)
		}
		return ""
	},
	"RL-04 without pulse evidence the exit status decides": func(s situation, got plan) string {
		sourceDead := s.pulse == AbsenceAlarmHeartbeatPulse && s.source.RequiresRecovery()
		if !s.structurallySound() || sourceDead || s.pulse != "" && s.fact != "unobserved" {
			return ""
		}
		if !s.running && s.exit != 0 {
			return wantAction(ActionKickstart, got)
		}
		return wantAction(ActionNone, got)
	},
	"the reason names what is wrong": func(_ situation, got plan) string {
		about := map[ActionType]string{ActionReinstall: "/bin/myjob", ActionBootstrap: planLabel}[got.action]
		if got.action == ActionKickstart && !strings.Contains(got.reason, planLabel) {
			about = AbsenceAlarmHeartbeatPulse
		}
		if !strings.Contains(got.reason, about) {
			return fmt.Sprintf("the reason doesn't name %s", about)
		}
		return ""
	},
}

func samePlan(s situation, got plan) string {
	if want := s.plan(); got != want {
		return fmt.Sprintf("want the same plan as %+v: %+v", s, want)
	}
	return ""
}

func TestPlanJobRulesHoldInEverySituation(t *testing.T) {
	failures := map[string]int{}
	eachSituation(func(s situation) {
		got := s.plan()
		for name, rule := range planRules {
			problem := rule(s, got)
			if problem == "" {
				continue
			}
			if failures[name]++; failures[name] == 1 {
				t.Errorf("%s:\n  in %+v\n  got %+v\n  %s", name, s, got, problem)
			}
		}
	})
	for name, n := range failures {
		t.Logf("%s: broken in %d situations", name, n)
	}
}

// RL-04 asks an operator to act on the alarm, so the reason says how long the
// pulse has been gone when that is known.
func TestPlanJobSaysHowLongAPulseHasBeenAbsent(t *testing.T) {
	s := situation{launchd: "loaded", running: true, pulse: planPulse, fact: "absent", source: PulseSourceFresh}
	if got := s.plan(); !strings.Contains(got.reason, "absent for 3h0m0s") {
		t.Errorf("reason = %q", got.reason)
	}
	s.fact = "undetermined"
	if got := s.plan(); strings.Contains(got.reason, "absent for") {
		t.Errorf("reason = %q, but nothing says since when", got.reason)
	}
}
