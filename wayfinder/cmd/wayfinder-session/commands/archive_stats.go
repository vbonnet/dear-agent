package commands

import (
	"encoding/json"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/history"
)

var archiveStatsJSON bool

// ArchiveStatsCmd summarizes how archived sessions moved through the phases.
var ArchiveStatsCmd = &cobra.Command{
	Use:   "archive-stats <root>",
	Short: "Summarize phase timing, gate rejections and rewinds across session histories",
	Long: `Read every WAYFINDER-HISTORY.jsonl under <root> and report, per phase,
how many sessions completed it, how long it stayed open, how often its gate
rejected a completion and how often sessions rewound to it.

The report describes how sessions move through the process. It does not
measure whether the delivered work was good. Byte-identical history copies are
counted once and Git internals are skipped. The command only reads.

Example:
	wayfinder session archive-stats ~/src/engram-research --json`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		report, err := history.ScanArchive(args[0])
		if err != nil {
			return fmt.Errorf("scan archive: %w", err)
		}
		if archiveStatsJSON {
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(report)
		}
		return writeArchiveStats(cmd.OutOrStdout(), report)
	},
}

func init() {
	ArchiveStatsCmd.Flags().BoolVar(&archiveStatsJSON, "json", false, "Print the report as JSON")
}

func writeArchiveStats(w io.Writer, r history.ArchiveReport) error {
	fmt.Fprintf(w, "Sessions: %d (from %d history files, %d duplicate, %d unreadable lines)\n",
		r.Sessions, r.HistoryFiles, r.DuplicateFiles, r.UnreadableLines)
	fmt.Fprintf(w, "Gate rejections: %d, in %d sessions\n", r.Rejections, r.SessionsWithRejection)
	if n := r.RejectionRecovery.Count; n > 0 {
		fmt.Fprintf(w, "Rejected completions later completed: %d, median %s after the first rejection; %d within %s\n",
			n, roundDuration(r.RejectionRecovery.Median), r.QuickRecoveries, history.QuickRecoveryWindow)
	}
	fmt.Fprintf(w, "Rewinds: %d\n\n", r.Rewinds)

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "Phase\tCompleted\tOpen p25\tOpen median\tOpen p75\tRejections\tRewinds to\t")
	for _, p := range r.Phases {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\t%d\t%d\t\n", p.Phase, p.SessionsCompleted,
			roundDuration(p.Duration.P25), roundDuration(p.Duration.Median), roundDuration(p.Duration.P75),
			p.Rejections, p.RewindsTo)
	}
	return tw.Flush()
}

func roundDuration(d time.Duration) string {
	if d == 0 {
		return "-"
	}
	return d.Round(time.Second).String()
}
