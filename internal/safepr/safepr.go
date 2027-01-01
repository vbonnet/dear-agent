// Package safepr is the policy core of safe-pr, the one sanctioned path for
// opening, closing, and reopening GitHub pull requests from agent sessions.
//
// # Why PRs are wrapped at all
//
// Raw `gh pr create` from an agent leaves no trace of WHY the PR exists: no
// wayfinder session, no plan, no telemetry. Untraced PRs spray CI and review
// quota (every PR triggers the full required-check suite plus bot review) and
// cannot be attributed or audited afterwards. The PreToolUse hook
// .claude/hooks/pretool-pr-guard therefore denies raw `gh pr create|close|
// reopen` in Bash, and this wrapper is the path it points to (AGENTS.md
// principle 9 — atomic action wrappers).
//
// What the wrapper guarantees by construction
//
//   - Only the verbs `create`, `close`, and `reopen` exist; everything else is refused.
//   - A PR carries a wayfinder session trace: the caller names an active
//     wayfinder project (--wayfinder flag or WAYFINDER_PROJECT_DIR env) whose
//     WAYFINDER-STATUS.md is active, and its canonical project name is stamped
//     into the PR body (create) or mutation comment (close/reopen).
//   - Interactive and unstampable forms (--web, --fill, --body-file, missing
//     --title) are refused so the run is deterministic and headless-safe.
package safepr

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/internal/mergeloop"
	"github.com/vbonnet/dear-agent/internal/sessionid"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/statusread"
)

// DefaultTimeout bounds a gh invocation so a wedged network call or an
// accidentally-interactive prompt fails fast instead of hanging the session.
const DefaultTimeout = 60 * time.Second

// Session identifies the active wayfinder session a PR is attributed to.
type Session struct {
	ID          string
	ProjectPath string
	// BeadID is the bead this session's PR should close, if known. It is the
	// first entry of the WAYFINDER-STATUS.md `beads:` list (wayfinder
	// auto-creates one bead per task at SETUP). When set, safe-pr folds a
	// "Closes <bead>" line into the create body; vroom-dispatch-direct's
	// reconcile reads that line to tie the merged PR back to its bead.
	BeadID string
	// RiskLevel is the level the session was planned at, XS to XL.
	RiskLevel string
}

// PlannedBelowCritical reports whether the session was planned at a level that
// asks for less than a critical change needs: below L, no rollback plan is
// required, and XS and S also skip DESIGN, SPEC and PLAN. It is false when the
// session names no level.
func (s *Session) PlannedBelowCritical() bool {
	return s.RiskLevel != "" && s.RiskLevel != "L" && s.RiskLevel != "XL"
}

// ResolveSessionDir picks the wayfinder project directory: the --wayfinder
// flag wins, then the WAYFINDER_PROJECT_DIR environment variable. An empty
// result is an error that teaches the caller both options.
func ResolveSessionDir(flagDir string) (string, error) {
	if flagDir != "" {
		return flagDir, nil
	}
	if env := os.Getenv("WAYFINDER_PROJECT_DIR"); env != "" {
		return env, nil
	}
	return "", fmt.Errorf("no wayfinder session given: pass --wayfinder <project-dir> or set " +
		"WAYFINDER_PROJECT_DIR to the directory containing WAYFINDER-STATUS.md. Every PR must " +
		"carry a wayfinder trace. In a current AGM session, escalate via: " +
		"agm escalate ask --kind blocked-action --context \"<why no session exists>\" \"create PR\". " +
		"Outside AGM, add --session <registered-session>; if no registered session exists, " +
		"ask the current user directly")
}

// LoadSession reads <dir>/WAYFINDER-STATUS.md and returns the session it
// describes. It fails unless the file exists, parses, carries a project_name
// and has schema 2.0 plus an active status. Canonical planning and in-progress
// sessions are active; completed, abandoned, and blocked sessions
// are not valid attribution targets for new PRs.
func LoadSession(dir string) (Session, error) {
	path := filepath.Join(dir, "WAYFINDER-STATUS.md")
	st, err := statusread.ParseFromDir(dir)
	if err != nil {
		return Session{}, fmt.Errorf("cannot load validated status from %s: %w — point --wayfinder/WAYFINDER_PROJECT_DIR "+
			"at a wayfinder project directory (the one holding WAYFINDER-STATUS.md)", path, err)
	}
	if !isActiveStatus(st.Status) {
		return Session{}, fmt.Errorf("wayfinder session %s is %q, not active — start or resume "+
			"a session with `wayfinder session start <project-name>` before opening PRs against it",
			st.ProjectName, st.Status)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	beadID := ""
	if len(st.Beads) > 0 {
		beadID = strings.TrimSpace(st.Beads[0])
	}
	return Session{ID: st.ProjectName, ProjectPath: abs, BeadID: beadID, RiskLevel: st.RiskLevel}, nil
}

func isActiveStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "planning", "in-progress":
		return true
	default:
		return false
	}
}

// Request is one validated safe-pr invocation.
type Request struct {
	Verb    string   // "create", "close", or "reopen"
	Session *Session // always required; set before calling Validate
	GhArgs  []string // caller's pass-through gh arguments
	// FixesPRs lists earlier pull requests this one fixes or follows up.
	// Each becomes a "Fixes-PR: #N" trailer line on create, so escaped
	// defects can be traced back to the change that introduced them.
	FixesPRs []int
	// RiskTier is the change's tier, and RiskReason says what makes it
	// critical. Both are stamped on create when set.
	RiskTier   mergeloop.RiskTier
	RiskReason string
}

// deniedCloseFlags are gh pr close flags that defeat the wrapper's purpose.
var deniedCloseFlags = map[string]string{
	"--delete-branch": "deleting the branch on close is irreversible and prevents reopening — " +
		"if the PR is truly abandoned, delete the branch separately after confirming",
}

// deniedCreateFlags are gh pr create flags that defeat the wrapper's purpose:
// --web hands off to a browser (interactive, untraceable), --fill* derive the
// body from commits so the trace cannot be stamped, --body-file/-F supplies a
// body we will not rewrite, and --editor is interactive by definition.
var deniedCreateFlags = map[string]string{
	"--web": "opens an interactive browser flow — the PR would be created outside the audited path",
	"-w":    "opens an interactive browser flow — the PR would be created outside the audited path",
	"--fill": "derives the body from commits, so the wayfinder trace cannot be stamped — pass " +
		"--title and --body explicitly",
	"--fill-first": "derives the body from commits, so the wayfinder trace cannot be stamped — pass " +
		"--title and --body explicitly",
	"--fill-verbose": "derives the body from commits, so the wayfinder trace cannot be stamped — pass " +
		"--title and --body explicitly",
	"--body-file": "supplies the body from a file safe-pr will not rewrite — pass --body instead",
	"-F":          "supplies the body from a file safe-pr will not rewrite — pass --body instead",
	"--editor":    "is interactive — agents must pass --title and --body explicitly",
	"-e":          "is interactive — agents must pass --title and --body explicitly",
}

// Validate enforces the request invariants. Error messages follow principle 2:
// say what was attempted, the right way, and why.
func (r *Request) Validate() error {
	switch r.Verb {
	case "create", "close", "reopen":
	default:
		return fmt.Errorf("safe-pr only supports `create`, `close`, and `reopen`, not %q — other gh pr verbs "+
			"(view, list, checks, diff) are read-only and need no wrapper; `merge` keeps its existing "+
			"review-gated path", r.Verb)
	}
	if r.Session == nil || r.Session.ID == "" {
		return fmt.Errorf("no wayfinder session resolved; this is a wrapper " +
			"bug — Validate must run after session resolution")
	}
	for i := 0; i < len(r.GhArgs); i++ {
		a := r.GhArgs[i]
		if a == "--" && r.Verb == "close" {
			break // gh reads everything after this as text. A -- that is an option's value never gets here.
		}
		flag := a
		if i := strings.IndexByte(a, '='); i > 0 {
			flag = a[:i]
		}
		var denied map[string]string
		switch r.Verb {
		case "create":
			denied = deniedCreateFlags
		case "close":
			switch a {
			case "-c", "--comment", "-R", "--repo":
				i++ // The next argument is a value, even if it starts with -d.
				continue
			}
			// gh accepts -d alone and in clusters such as -dR owner/repo.
			if strings.HasPrefix(flag, "-d") {
				flag = "--delete-branch"
			}
			denied = deniedCloseFlags
		}
		if why, bad := denied[flag]; bad {
			return fmt.Errorf("refusing %q: it %s", a, why)
		}
	}
	if len(r.FixesPRs) > 0 && r.Verb != "create" {
		return fmt.Errorf("--fixes applies only to safe-pr create; a %s comment is not a "+
			"durable place to record which change this one repairs", r.Verb)
	}
	for _, n := range r.FixesPRs {
		if n <= 0 {
			return fmt.Errorf("--fixes %d is not a pull request number; pass the number of the "+
				"earlier PR this change fixes or follows up", n)
		}
	}
	if r.Verb == "create" {
		if !hasFlag(r.GhArgs, "--title", "-t") {
			return fmt.Errorf("safe-pr create requires an explicit --title (and --body) so the run " +
				"is deterministic and headless-safe — gh would otherwise drop into an interactive prompt")
		}
	}
	if r.Verb == "close" || r.Verb == "reopen" {
		if !hasText(r.GhArgs, "--comment", "-c") {
			return fmt.Errorf("safe-pr %s requires an explicit --comment explaining why the PR "+
				"is being mutated — unattributed state changes are invisible to reviewers and cannot be audited; "+
				"use: safe-pr %s --wayfinder <dir> --comment \"reason\" <number>", r.Verb, r.Verb)
		}
	}
	if err := r.checkSessionLeak(); err != nil {
		return err
	}
	return nil
}

// checkSessionLeak refuses to publish a PR whose title, body, or comment
// carries a Claude Code session reference.
//
// Every pass-through argument is scanned, not just the value of --title/--body/
// --comment: the leak is the published text, and gh accepts it in split
// ("--body" "x"), inline ("--body=x"), and label/assignee positions alike.
// Scanning the whole argv means a new gh flag cannot silently open a new hole.
//
// This rejects rather than redacts. safe-pr is relaying an author's words, and
// a wrapper that quietly rewrote them would publish something the author never
// wrote — worse than refusing. sessionid.Redact exists for callers that own
// their text.
func (r *Request) checkSessionLeak() error {
	for _, a := range r.GhArgs {
		findings := sessionid.Scan(a)
		if len(findings) == 0 {
			continue
		}
		return fmt.Errorf("refusing to publish: this %s carries a private Claude Code session "+
			"reference:\n%s\nA session reference addresses a private transcript, gives reviewers "+
			"nothing, and is permanent once pushed — squash-merge folds it into main's history. "+
			"Remove it and re-run; describe what changed and why instead of linking the session",
			r.Verb, sessionid.Describe(findings))
	}
	return nil
}

// Trailer renders the attribution block stamped onto the PR. On create it
// also lists each earlier PR this one fixes, one "Fixes-PR: #N" line apiece,
// and the change's risk tier.
func (r *Request) Trailer() string {
	var b strings.Builder
	fmt.Fprintf(&b, "---\nWayfinder-Session: %s\nWayfinder-Project: %s",
		r.Session.ID, filepath.Base(r.Session.ProjectPath))
	if r.Verb == "create" {
		for _, n := range r.FixesPRs {
			fmt.Fprintf(&b, "\nFixes-PR: #%d", n)
		}
		r.writeRisk(&b)
	}
	return b.String()
}

// writeRisk adds the change's tier next to the level its session was planned
// at, so whoever merges it sees when the two disagree.
func (r *Request) writeRisk(b *strings.Builder) {
	if r.RiskTier == "" {
		return
	}
	fmt.Fprintf(b, "\nRisk-Tier: %s", r.RiskTier)
	if r.RiskReason != "" {
		fmt.Fprintf(b, " (%s)", r.RiskReason)
	}
	if r.Session.RiskLevel == "" {
		return
	}
	fmt.Fprintf(b, "\nWayfinder-Risk-Level: %s", r.Session.RiskLevel)
	if r.RiskTier == mergeloop.TierCritical && r.Session.PlannedBelowCritical() {
		b.WriteString(" (critical work is planned at L or XL)")
	}
}

// StampedArgs returns the final gh argv (after "gh"): the verb mapped to
// `pr <verb>` with the trace trailer folded into --body (create) or
// --comment (close/reopen), appending the flag when the caller did not pass one.
//
// On create, when the session carries a bead, a "Closes <bead>" line is folded
// in above the trace trailer so the PR auto-closes its bead on merge — unless
// the caller already referenced the bead in their args (no duplicate line).
func (r *Request) StampedArgs() []string {
	target, short := "--body", "-b"
	if r.Verb == "close" || r.Verb == "reopen" {
		target, short = "--comment", "-c"
	}
	trailer := r.Trailer()
	if r.Verb == "create" && r.Session != nil && r.Session.BeadID != "" &&
		!referencesBead(r.GhArgs, r.Session.BeadID) {
		trailer = "Closes " + r.Session.BeadID + "\n\n" + trailer
	}
	args := append([]string{"pr", r.Verb}, stampFlag(r.GhArgs, target, short, trailer)...)
	return args
}

// referencesBead reports whether any pass-through arg already mentions beadID,
// so safe-pr does not stamp a second "Closes <bead>" line when the caller wrote
// their own.
func referencesBead(args []string, beadID string) bool {
	for _, a := range args {
		if strings.Contains(a, beadID) {
			return true
		}
	}
	return false
}

// flagValue reads args[i] as long or short in any form gh takes: "--body x",
// "--body=x", "-b x", "-b=x". It returns the index of the argument that holds
// the value and the text in front of the value there. The index is past the end
// when the value is missing.
func flagValue(args []string, i int, long, short string) (at int, prefix string, ok bool) {
	switch a := args[i]; {
	case a == long || a == short:
		return i + 1, "", true
	case strings.HasPrefix(a, long+"="):
		return i, long + "=", true
	case strings.HasPrefix(a, short+"="):
		return i, short + "=", true
	}
	return i, "", false
}

// stampFlag appends trailer to every value of long or short in args; when the
// flag is absent it is appended with the trailer as its whole value.
func stampFlag(args []string, long, short, trailer string) []string {
	out := slices.Clone(args)
	stamped := false
	for i := 0; i < len(out); i++ {
		at, _, ok := flagValue(out, i, long, short)
		if !ok || at == len(out) {
			continue
		}
		out[at] += "\n\n" + trailer
		stamped = true
		i = at
	}
	if !stamped {
		out = append(out, long, trailer)
	}
	return out
}

// hasText reports whether args carry the flag and no value of it is blank. A
// blank one would leave the trace trailer standing where the text belongs. The
// form "-cx" does not count: it would go out without the trailer.
func hasText(args []string, long, short string) bool {
	found := false
	for i := 0; i < len(args); i++ {
		at, prefix, ok := flagValue(args, i, long, short)
		switch {
		case !ok && strings.HasPrefix(args[i], short):
			return false
		case !ok:
			continue
		case at == len(args) || strings.TrimSpace(args[at][len(prefix):]) == "":
			return false
		}
		found = true
		i = at
	}
	return found
}

func hasFlag(args []string, long, short string) bool {
	for i := range args {
		if _, _, ok := flagValue(args, i, long, short); ok {
			return true
		}
	}
	return false
}

// AuditRecord is one JSONL line in the safe-pr audit log. Every invocation —
// success or refusal — leaves a line, the same durable-trail contract
// src-recovery established for ~/src writes.
type AuditRecord struct {
	Time      string   `json:"time"`
	Verb      string   `json:"verb"`
	Dir       string   `json:"dir"`
	Args      []string `json:"args"`
	SessionID string   `json:"session_id,omitempty"`
	PRURL     string   `json:"pr_url,omitempty"`
	ExitCode  int      `json:"exit_code"`
	Error     string   `json:"error,omitempty"`
}

// AppendAudit appends rec to ~/.local/state/dear-agent/safe-pr.log, creating
// the directory on first use. Audit failures are returned, not fatal — the
// caller decides whether a PR should fail because the log could not be
// written (it should not).
func AppendAudit(home string, rec AuditRecord) (err error) {
	if home == "" {
		home = "/tmp"
	}
	dir := filepath.Join(home, ".local", "state", "dear-agent")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("cannot create audit log dir %s: %w", dir, err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "safe-pr.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("cannot open audit log: %w", err)
	}
	// Closing a writable handle can surface deferred write errors (flush
	// failures, full disk). Capture the close error, but never let it mask
	// an earlier write error.
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("cannot close audit log: %w", cerr)
		}
	}()
	line, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("cannot marshal audit record: %w", err)
	}
	if _, err = f.Write(append(line, '\n')); err != nil {
		return err
	}
	return nil
}
