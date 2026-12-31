package validator

import (
	"fmt"
	"strings"
)

// Verification gate names recorded in the ledger.
const (
	GateFailFirst        = "fail-first"
	GateCodeChange       = "code-change"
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
// completions can be found with one query.
func (l *GateLedger) Stamp() string {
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
