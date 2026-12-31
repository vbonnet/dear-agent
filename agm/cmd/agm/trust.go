package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/vbonnet/dear-agent/agm/internal/ops"
)

var (
	trustEventType       string
	trustEventDetail     string
	trustSubjectBy       string
	trustSubjectSince    time.Duration
	trustSubjectMarkdown bool
)

var trustCmd = &cobra.Command{
	Use:   "trust",
	Short: "Trust protocol — track agent session reliability",
	Args:  cobra.ArbitraryArgs,
	RunE:  groupRunE,
}

var trustScoreCmd = &cobra.Command{
	Use:   "score <session-name>",
	Short: "Show trust score for a session",
	Args:  cobra.ExactArgs(1),
	RunE:  runTrustScore,
}

var trustHistoryCmd = &cobra.Command{
	Use:   "history <session-name>",
	Short: "Show trust events for a session",
	Args:  cobra.ExactArgs(1),
	RunE:  runTrustHistory,
}

var trustRecordCmd = &cobra.Command{
	Use:   "record <session-name>",
	Short: "Record a trust event for a session",
	Long: `Record a trust event for a session. Event types:
  success            Task completed correctly (+5)
  false_completion   Claimed done but wasn't (-15)
  stall              Session stalled (-5)
  error_loop         Stuck in error loop (-3)
  permission_churn   Excessive permission prompts (-1)`,
	Args: cobra.ExactArgs(1),
	RunE: runTrustRecord,
}

var trustLeaderboardCmd = &cobra.Command{
	Use:   "leaderboard",
	Short: "Show all sessions ranked by trust score",
	Args:  cobra.NoArgs,
	RunE:  runTrustLeaderboard,
}

var trustSubjectsCmd = &cobra.Command{
	Use:   "subjects",
	Short: "Show trust evidence pooled by harness and model",
	Long: `Show trust events pooled across sessions by the configuration that did
the work. Sessions usually live for one task, so per-session scores rarely
build up evidence; this view counts events per harness, model, or both.
It reports counts, not a score. Events recorded before subjects were
captured are grouped as "unknown".`,
	Args: cobra.NoArgs,
	RunE: runTrustSubjects,
}

func init() {
	trustSubjectsCmd.Flags().StringVar(&trustSubjectBy, "by", string(ops.TrustGroupHarnessModel), "Group by: harness, model, harness-model")
	trustSubjectsCmd.Flags().DurationVar(&trustSubjectSince, "since", 0, "Only events in this look-back window (e.g. 720h for 30 days); 0 means all")
	trustSubjectsCmd.Flags().BoolVar(&trustSubjectMarkdown, "markdown", false, "Print a Markdown table for pasting into a retrospective")
	trustRecordCmd.Flags().StringVar(&trustEventType, "event", "", "Event type (required): success, false_completion, stall, error_loop, permission_churn")
	trustRecordCmd.Flags().StringVar(&trustEventDetail, "detail", "", "Optional detail message")
	_ = trustRecordCmd.MarkFlagRequired("event")

	trustCmd.AddCommand(trustScoreCmd)
	trustCmd.AddCommand(trustHistoryCmd)
	trustCmd.AddCommand(trustRecordCmd)
	trustCmd.AddCommand(trustLeaderboardCmd)
	trustCmd.AddCommand(trustSubjectsCmd)
	rootCmd.AddCommand(trustCmd)
}

func runTrustScore(_ *cobra.Command, args []string) error {
	opCtx := newOpContext()

	result, err := ops.TrustScore(opCtx, &ops.TrustScoreRequest{
		SessionName: args[0],
	})
	if err != nil {
		return handleError(err)
	}

	return printResult(result, func() {
		printTrustScoreText(result)
	})
}

func runTrustHistory(_ *cobra.Command, args []string) error {
	opCtx := newOpContext()

	result, err := ops.TrustHistory(opCtx, &ops.TrustHistoryRequest{
		SessionName: args[0],
	})
	if err != nil {
		return handleError(err)
	}

	return printResult(result, func() {
		printTrustHistoryText(result)
	})
}

func runTrustRecord(_ *cobra.Command, args []string) error {
	// Storage lets TrustRecord stamp the session's harness and model. Without
	// it the event is still worth keeping, but it pools under "unknown", so
	// say so rather than drop the attribution silently.
	opCtx, cleanup, storageErr := newOpContextWithStorage()
	if storageErr != nil {
		opCtx, cleanup = newOpContext(), func() {}
	}
	defer cleanup()

	result, err := ops.TrustRecord(opCtx, &ops.TrustRecordRequest{
		SessionName: args[0],
		EventType:   trustEventType,
		Detail:      trustEventDetail,
	})
	if err != nil {
		return handleError(err)
	}
	if storageErr != nil {
		// Said only once the event is written, so a refused event is not
		// reported as recorded.
		fmt.Fprintf(os.Stderr, "Warning: session storage unavailable (%v); recorded without harness and model\n", storageErr)
	}

	warnTrustAttribution(result)
	return printResult(result, func() {
		fmt.Printf("Recorded %s event for %s\n", result.Event.EventType, result.Event.SessionName)
		if result.Event.Detail != "" {
			fmt.Printf("  Detail: %s\n", result.Event.Detail)
		}
	})
}

func runTrustLeaderboard(_ *cobra.Command, _ []string) error {
	opCtx := newOpContext()

	result, err := ops.TrustLeaderboard(opCtx)
	if err != nil {
		return handleError(err)
	}

	return printResult(result, func() {
		printTrustLeaderboardText(result)
	})
}

func printTrustScoreText(r *ops.TrustScoreResult) {
	fmt.Printf("Trust Score: %s — %d/100\n\n", r.SessionName, r.Score)

	if len(r.Breakdown) == 0 {
		fmt.Println("  No events recorded yet.")
		return
	}

	fmt.Println("  Breakdown:")
	for _, b := range r.Breakdown {
		sign := "+"
		if b.Delta < 0 {
			sign = ""
		}
		fmt.Printf("    %-20s  %d event(s)  %s%d\n", b.EventType, b.Count, sign, b.Delta)
	}
	fmt.Printf("\n  Total events: %d\n", r.TotalEvents)
}

func printTrustHistoryText(r *ops.TrustHistoryResult) {
	fmt.Printf("Trust History: %s (%d events)\n\n", r.SessionName, r.Total)

	if len(r.Events) == 0 {
		fmt.Println("  No events recorded yet.")
		return
	}

	for _, e := range r.Events {
		ts := e.Timestamp.Format("2006-01-02 15:04:05")
		detail := ""
		if e.Detail != "" {
			detail = " — " + e.Detail
		}
		fmt.Printf("  [%s] %s%s\n", ts, e.EventType, detail)
	}
}

func printTrustLeaderboardText(r *ops.TrustLeaderboardResult) {
	if len(r.Entries) == 0 {
		fmt.Println("No sessions with trust data.")
		return
	}

	fmt.Printf("%-30s  %5s  %6s\n", "SESSION", "SCORE", "EVENTS")
	fmt.Println(strings.Repeat("-", 45))
	for _, e := range r.Entries {
		fmt.Printf("%-30s  %5d  %6d\n", e.SessionName, e.Score, e.TotalEvents)
	}
}

func runTrustSubjects(_ *cobra.Command, _ []string) error {
	opCtx := newOpContext()

	if trustSubjectSince < 0 {
		return handleError(ops.ErrInvalidInput("since", "--since must not be negative; use 0 for all events"))
	}
	req := &ops.TrustBySubjectRequest{By: ops.TrustSubjectGroup(trustSubjectBy)}
	if trustSubjectSince > 0 {
		req.Since = time.Now().Add(-trustSubjectSince)
	}
	result, err := ops.TrustBySubject(opCtx, req)
	if err != nil {
		return handleError(err)
	}

	// --markdown is an explicit format request, so it wins over the agent-mode
	// JSON default: the documented use is redirecting the table into a
	// retrospective, where stdout is not a terminal.
	if trustSubjectMarkdown {
		fmt.Print(renderTrustSubjectsMarkdown(result))
		return nil
	}
	return printResult(result, func() {
		printTrustSubjectsText(result)
	})
}

func printTrustSubjectsText(r *ops.TrustBySubjectResult) {
	defer printTrustReadFailures(r.Incomplete)
	if len(r.Entries) == 0 {
		fmt.Println("No sessions with trust data.")
		return
	}

	fmt.Printf("%-40s  %8s  %6s  %s\n", strings.ToUpper(string(r.By)), "SESSIONS", "EVENTS", "COUNTS")
	fmt.Println(strings.Repeat("-", 80))
	for _, e := range r.Entries {
		var parts []string
		for _, et := range trustCountOrder(e.Counts) {
			parts = append(parts, fmt.Sprintf("%s=%d", et, e.Counts[et]))
		}
		fmt.Printf("%-40s  %8d  %6d  %s\n", e.Subject, e.Sessions, e.TotalEvents, strings.Join(parts, " "))
	}
}

// renderTrustSubjectsMarkdown renders the pooled evidence as a table for a
// DEAR retrospective: one row per subject, one column per outcome event.
// It reports counts and leaves judging them to the retro's author.
func renderTrustSubjectsMarkdown(r *ops.TrustBySubjectResult) string {
	var b strings.Builder
	window := "all recorded events"
	if !r.Since.IsZero() {
		window = "events since " + r.Since.UTC().Format(time.RFC3339Nano)
	}
	fmt.Fprintf(&b, "Trust evidence by %s (%s):\n\n", r.By, window)
	if len(r.Entries) == 0 {
		if n := len(r.Incomplete); n > 0 {
			// Not the same as an empty window: evidence may be in the part
			// that could not be read.
			fmt.Fprintf(&b, "_No readable trust events in this window, but %d trust log(s) could not be read in full, so there may be events that are not shown._\n", n)
			return b.String()
		}
		b.WriteString("_No trust events in this window._\n")
		return b.String()
	}
	cols := []ops.TrustEventType{
		ops.TrustEventSuccess,
		ops.TrustEventFalseCompletion,
		ops.TrustEventQualityGateFailure,
		ops.TrustEventEscapedFailure,
	}
	fmt.Fprintf(&b, "| %s | sessions |", r.By)
	for _, c := range cols {
		fmt.Fprintf(&b, " %s |", c)
	}
	b.WriteString(" other |\n|---|---:|")
	for range cols {
		b.WriteString("---:|")
	}
	b.WriteString("---:|\n")
	for _, e := range r.Entries {
		fmt.Fprintf(&b, "| %s | %d |", markdownCell(e.Subject), e.Sessions)
		shown := 0
		for _, c := range cols {
			fmt.Fprintf(&b, " %d |", e.Counts[c])
			shown += e.Counts[c]
		}
		fmt.Fprintf(&b, " %d |\n", e.TotalEvents-shown)
	}
	if n := len(r.Incomplete); n > 0 {
		fmt.Fprintf(&b, "\n_%d trust log(s) could not be read in full, so these counts are a lower bound._\n", n)
	}
	return b.String()
}

// markdownCellEscaper keeps a value inside one table cell: a pipe would end
// the cell and a line break the row. Harness and model names come from
// session manifests, so they are not guaranteed to be tame.
var markdownCellEscaper = strings.NewReplacer("|", "\\|", "\r\n", " ", "\n", " ", "\r", " ")

func markdownCell(s string) string { return markdownCellEscaper.Replace(s) }

// warnQualityGateTrust says on stderr when a quality-gate run's trust event
// went unrecorded or was recorded with partial attribution; the same facts are
// in the result's trust and trust_error fields for JSON readers.
func warnQualityGateTrust(result *ops.RunQualityGatesResult) {
	if result.TrustError != "" {
		fmt.Fprintf(os.Stderr, "Warning: quality gate result not recorded as trust evidence: %s\n", result.TrustError)
	}
	if result.Trust != nil {
		warnTrustAttribution(result.Trust)
	}
}

// warnTrustAttribution tells the operator, on stderr, when an event was
// recorded without a harness and model and why, so a failed lookup is not
// mistaken for a session that has no subject.
func warnTrustAttribution(r *ops.TrustRecordResult) {
	switch r.Attribution {
	case ops.TrustAttributionNotFound:
		fmt.Fprintf(os.Stderr, "Warning: no session %q in storage; recorded without harness and model\n", r.Event.SessionName)
	case ops.TrustAttributionLookupFailed:
		fmt.Fprintf(os.Stderr, "Warning: could not look up session %q (%s); recorded without harness and model\n", r.Event.SessionName, r.AttributionError)
	case ops.TrustAttributionModelUnverified:
		fmt.Fprintf(os.Stderr, "Warning: could not read the reported model for session %q (%s); recorded without a model\n", r.Event.SessionName, r.AttributionError)
	case ops.TrustAttributionResolved, ops.TrustAttributionNoStorage:
		// Resolved needs no warning; a missing store is warned about where
		// the store failed to open.
	}
}

// trustCountOrder lists the event types present in counts: the current types
// in their usual order, then any others (from older logs) sorted by name, so
// historical evidence is shown rather than dropped.
func trustCountOrder(counts map[ops.TrustEventType]int) []ops.TrustEventType {
	var order []ops.TrustEventType
	known := map[ops.TrustEventType]bool{}
	for _, et := range ops.ValidTrustEventTypes() {
		known[et] = true
		if counts[et] > 0 {
			order = append(order, et)
		}
	}
	var rest []ops.TrustEventType
	for et, n := range counts {
		if !known[et] && n > 0 {
			rest = append(rest, et)
		}
	}
	slices.Sort(rest)
	return append(order, rest...)
}

// printTrustReadFailures warns that the counts above are a lower bound.
func printTrustReadFailures(failures []ops.TrustReadFailure) {
	if len(failures) == 0 {
		return
	}
	fmt.Printf("\nWarning: %d trust log(s) could not be read in full; counts are a lower bound.\n", len(failures))
	for _, f := range failures {
		fmt.Printf("  %s: %s\n", f.SessionName, f.Error)
	}
}
