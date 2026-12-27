package validator

import (
	"fmt"
	"strings"
	"time"
)

// Verification gate names recorded in the ledger.
const (
	GateFailFirst        = "fail-first"
	GateBuild            = "build"
	GateTests            = "tests"
	GateCodeVerification = "code-verification"
	GateReview           = "review"
)

// Gate results recorded in the ledger.
const (
	ResultPassed    = "passed"
	ResultSkipped   = "skipped"    // the gate's command or provider did not run
	ResultNotPassed = "not-passed" // it ran, did not pass, and was advisory
)

// GateEntry is one verification gate's outcome for a phase completion.
type GateEntry struct {
	Gate   string
	Result string // ResultPassed, ResultSkipped or ResultNotPassed
	Reason string // why it was skipped or did not pass, or a note such as "cached"
}

// Passed reports whether the gate ran and passed.
func (e GateEntry) Passed() bool { return e.Result == ResultPassed }

func (e GateEntry) String() string {
	if e.Reason == "" {
		return e.Gate + "=" + e.Result
	}
	return fmt.Sprintf("%s=%s (%s)", e.Gate, e.Result, e.Reason)
}

// GateLedger records which verification gates ran during a completion, which
// were skipped, and which ran without passing where the gate is advisory. Gates that skip still let the phase complete;
// the ledger makes that visible instead of letting a skip read as a pass.
// A nil ledger records nothing.
type GateLedger struct {
	entries []GateEntry

	// switchedOff names the one gate an ablation run leaves out. Nothing
	// outside this package's tests sets it (WFVALID-38), so a real session
	// always runs every gate.
	switchedOff string
	// observe, when set, is told what each gate that ran took and returned.
	observe func(gate string, took time.Duration, err error)
}

// next returns an empty ledger for another transition of the same run, so a
// switched-off gate stays off and stays on the record.
func (l *GateLedger) next() *GateLedger {
	if l == nil {
		return &GateLedger{}
	}
	// Keep the run settings without creating a second writer for the
	// test-only switch. Each transition owns its own entries.
	next := *l
	next.entries = nil
	return &next
}

func (l *GateLedger) record(gate, result, reason string) {
	if l != nil {
		l.entries = append(l.entries, GateEntry{Gate: gate, Result: result, Reason: reason})
	}
}

func (l *GateLedger) pass(gate, note string)     { l.record(gate, ResultPassed, note) }
func (l *GateLedger) skip(gate, reason string)   { l.record(gate, ResultSkipped, reason) }
func (l *GateLedger) notPassed(gate, why string) { l.record(gate, ResultNotPassed, why) }

// Entries returns the recorded outcomes in the order the gates ran.
func (l *GateLedger) Entries() []GateEntry {
	if l == nil {
		return nil
	}
	return append([]GateEntry(nil), l.entries...)
}

// Stamp summarises the ledger for a commit trailer and the history log.
// It returns "none" when no verification gate passed, so unverified
// completions can be found with one query. A run with a gate switched off
// starts with that gate's name, so it can never be read as a full run.
func (l *GateLedger) Stamp() string {
	if l != nil && l.switchedOff != "" {
		return "gate-off=" + l.switchedOff + "; " + l.outcomes()
	}
	return l.outcomes()
}

func (l *GateLedger) outcomes() string {
	entries := l.Entries()
	anyPassed := false
	parts := make([]string, 0, len(entries))
	for _, e := range entries {
		anyPassed = anyPassed || e.Passed()
		parts = append(parts, e.String())
	}
	if !anyPassed {
		if len(parts) == 0 {
			return "none"
		}
		return "none; " + strings.Join(parts, "; ")
	}
	return strings.Join(parts, "; ")
}
