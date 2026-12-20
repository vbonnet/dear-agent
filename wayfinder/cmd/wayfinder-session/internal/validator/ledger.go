package validator

import (
	"fmt"
	"strings"
)

// Verification gate names recorded in the ledger.
const (
	GateBuild            = "build"
	GateTests            = "tests"
	GateCodeVerification = "code-verification"
	GateReview           = "review"
)

// GateEntry is one verification gate's outcome for a phase completion.
type GateEntry struct {
	Gate   string
	Passed bool   // false means the gate was skipped
	Reason string // why it was skipped, or a note such as "cached"
}

func (e GateEntry) String() string {
	result := "skipped"
	if e.Passed {
		result = "passed"
	}
	if e.Reason == "" {
		return e.Gate + "=" + result
	}
	return fmt.Sprintf("%s=%s (%s)", e.Gate, result, e.Reason)
}

// GateLedger records which verification gates ran during a completion and
// which were skipped, and why. Gates that skip still let the phase complete;
// the ledger makes that visible instead of letting a skip read as a pass.
// A nil ledger records nothing.
type GateLedger struct {
	entries []GateEntry
}

func (l *GateLedger) pass(gate, note string) {
	if l != nil {
		l.entries = append(l.entries, GateEntry{Gate: gate, Passed: true, Reason: note})
	}
}

func (l *GateLedger) skip(gate, reason string) {
	if l != nil {
		l.entries = append(l.entries, GateEntry{Gate: gate, Reason: reason})
	}
}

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
		anyPassed = anyPassed || e.Passed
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
