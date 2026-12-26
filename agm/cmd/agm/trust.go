package main

import (
	"fmt"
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
	opCtx := newOpContext()

	result, err := ops.TrustRecord(opCtx, &ops.TrustRecordRequest{
		SessionName: args[0],
		EventType:   trustEventType,
		Detail:      trustEventDetail,
	})
	if err != nil {
		return handleError(err)
	}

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

	req := &ops.TrustBySubjectRequest{By: ops.TrustSubjectGroup(trustSubjectBy)}
	if trustSubjectSince > 0 {
		req.Since = time.Now().Add(-trustSubjectSince)
	}
	result, err := ops.TrustBySubject(opCtx, req)
	if err != nil {
		return handleError(err)
	}

	return printResult(result, func() {
		if trustSubjectMarkdown {
			fmt.Print(renderTrustSubjectsMarkdown(result))
			return
		}
		printTrustSubjectsText(result)
	})
}

func printTrustSubjectsText(r *ops.TrustBySubjectResult) {
	if len(r.Entries) == 0 {
		fmt.Println("No sessions with trust data.")
		return
	}

	fmt.Printf("%-40s  %8s  %6s  %s\n", strings.ToUpper(string(r.By)), "SESSIONS", "EVENTS", "COUNTS")
	fmt.Println(strings.Repeat("-", 80))
	for _, e := range r.Entries {
		var parts []string
		for _, et := range ops.ValidTrustEventTypes() {
			if n := e.Counts[et]; n > 0 {
				parts = append(parts, fmt.Sprintf("%s=%d", et, n))
			}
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
		window = "events since " + r.Since.UTC().Format("2006-01-02")
	}
	fmt.Fprintf(&b, "Trust evidence by %s (%s):\n\n", r.By, window)
	if len(r.Entries) == 0 {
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
		fmt.Fprintf(&b, "| %s | %d |", e.Subject, e.Sessions)
		shown := 0
		for _, c := range cols {
			fmt.Fprintf(&b, " %d |", e.Counts[c])
			shown += e.Counts[c]
		}
		fmt.Fprintf(&b, " %d |\n", e.TotalEvents-shown)
	}
	return b.String()
}
