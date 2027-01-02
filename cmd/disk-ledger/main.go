// Command disk-ledger reports which agent runs are leaking disk and whether
// the reclaim path is actually reclaiming anything.
//
// It exists because free-space thresholds answer the wrong question. The host
// watchdog reported "build caches: 14 found, 0 reaped ... Status: OK" while
// the shared Go build cache alone held 44 GiB, because its reaper only ever
// scanned /tmp and TMPDIR and nothing checked the shared roots at all. A
// collector that reclaims nothing looks exactly like an idle healthy host
// unless something also asserts that the tracked roots are within budget.
//
// Exit codes follow the health-binary contract used by the other *-health
// commands so absence-alarm can consume this directly:
//
//	0  healthy
//	1  degraded (over budget, or leaks attributable to dead owners)
//	2  down     (the reclaim path is silently doing nothing)
//	3  usage error
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vbonnet/dear-agent/internal/fileutil"
	"github.com/vbonnet/dear-agent/pkg/diskledger"
)

const (
	exitHealthy  = 0
	exitDegraded = 1
	exitDown     = 2
	exitUsage    = 3
)

// report is the machine-readable shape emitted with --json.
type report struct {
	At               time.Time                `json:"at"`
	Roots            []diskledger.RootVerdict `json:"roots"`
	Health           diskledger.ReclaimHealth `json:"reclaim_health"`
	UnverifiedOwners int                      `json:"unverified_owners,omitempty"`
	UnverifiedGrowth []diskledger.Record      `json:"unverified_growth,omitempty"`
	Leaks            []diskledger.Record      `json:"leaks,omitempty"`
	LeakedBytes      int64                    `json:"leaked_bytes_total"`
	Exit             int                      `json:"exit"`
}

func main() {
	code, err := run(os.Args[1:], os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "disk-ledger:", err)
	}
	os.Exit(code)
}

func run(args []string, stdout, stderr io.Writer) (int, error) {
	fs := flag.NewFlagSet("disk-ledger", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		asJSON      = fs.Bool("json", false, "Emit the report as JSON")
		ledgerP     = fs.String("ledger", "", "Ledger JSONL path (default ~/.agm/logs/diskledger.jsonl)")
		grace       = fs.Duration("grace", time.Hour, "Ignore open entries younger than this")
		window      = fs.Duration("window", 24*time.Hour, "Window for the bytes-reclaimed check")
		reclaimed   = fs.Int64("bytes-reclaimed", -1, "Measured bytes returned for --reclaim-root in the window (default unobserved)")
		reclaimRoot = fs.String("reclaim-root", "", "Tracked root name for --bytes-reclaimed")
		heartbeat   = fs.String("heartbeat", "", "Write each verdict here, with healthy_at only on success")
	)
	if perr := fs.Parse(args); perr != nil {
		// Usage errors are already rendered to stderr by the flag package;
		// returning them again would double-print.
		return exitUsage, nil //nolint:nilerr // flag package already reported it
	}

	if !validArguments(fs.NArg(), *grace, *window, *reclaimed) {
		return exitUsage, fmt.Errorf("expected only flags, a nonnegative grace period, a positive window and reclaimed bytes >= -1")
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return exitUsage, fmt.Errorf("resolve home: %w", err)
	}

	budgets := diskledger.DefaultRootBudgets(home)
	observed, err := reclaimEvidence(budgets, *reclaimRoot, *reclaimed)
	if err != nil {
		return exitUsage, err
	}
	roots := diskledger.EvaluateRoots(budgets)

	ledgerPath := *ledgerP
	if ledgerPath == "" {
		if ledgerPath, err = diskledger.DefaultPath(); err != nil {
			return exitUsage, err
		}
	}
	if err := validateHeartbeatPath(*heartbeat, ledgerPath); err != nil {
		return exitUsage, err
	}
	recs, err := diskledger.ReadRecords(ledgerPath)
	if err != nil {
		return exitUsage, fmt.Errorf("read ledger: %w", err)
	}
	leaks, unverified := reconcileRuns(recs, *grace)

	health := diskledger.CheckReclaimHealth(roots, observed, *window)

	rep := buildReport(roots, health, leaks, unverified)

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return exitUsage, err
		}
	} else {
		writeText(stdout, rep)
	}

	if *heartbeat != "" {
		// Best-effort: a heartbeat that cannot be written must not change the
		// health verdict, but its absence is itself what absence-alarm watches,
		// so the failure is reported rather than swallowed.
		if herr := writeHeartbeat(*heartbeat, rep); herr != nil {
			fmt.Fprintf(stderr, "disk-ledger: write heartbeat: %v\n", herr)
		}
	}
	return rep.Exit, nil
}

func buildReport(roots []diskledger.RootVerdict, health diskledger.ReclaimHealth, records []diskledger.Record, unverified int) report {
	rep := report{At: time.Now(), Roots: roots, Health: health, UnverifiedOwners: unverified}
	for _, rec := range records {
		if rec.Usage.Partial {
			rep.UnverifiedGrowth = append(rep.UnverifiedGrowth, rec)
			continue
		}
		rep.Leaks = append(rep.Leaks, rec)
		rep.LeakedBytes += rec.LeakedBytes
	}
	rep.Exit = exitFor(health, rep.Leaks)
	if rep.UnverifiedOwners > 0 || len(rep.UnverifiedGrowth) > 0 {
		rep.Exit = max(rep.Exit, exitDegraded)
	}
	return rep
}

// Before the first run, publishing a heartbeat must not turn the future
// ledger into a directory or occupy a directory the ledger will need.
func validateHeartbeatPath(heartbeat, ledger string) error {
	if heartbeat == "" {
		return nil
	}
	hi, hname := existingAncestor(heartbeat)
	li, lname := existingAncestor(ledger)
	if !os.SameFile(hi, li) {
		return nil
	}
	if hname == lname {
		return fmt.Errorf("--heartbeat names the ledger %s and would replace it", ledger)
	}
	sep := string(filepath.Separator)
	if strings.HasPrefix(hname, lname+sep) || strings.HasPrefix(lname, hname+sep) {
		return fmt.Errorf("--heartbeat %s and --ledger %s cannot be nested file paths", heartbeat, ledger)
	}
	return nil
}

// Use the same physical parent resolution as the writer, including when
// the spelling ends in a directory suffix that Stat would reject on a file.
func existingAncestor(path string) (os.FileInfo, string) {
	path, err := diskledger.ResolvePath(path)
	if err != nil {
		return nil, ""
	}
	var missing string
	for {
		info, err := os.Stat(path)
		if !os.IsNotExist(err) {
			return info, missing
		}
		dir := filepath.Dir(path)
		if dir == path {
			return nil, missing
		}
		path, missing = dir, filepath.Join(filepath.Base(path), missing)
	}
}

func validArguments(extra int, grace, window time.Duration, reclaimed int64) bool {
	return extra == 0 && grace >= 0 && window > 0 && reclaimed >= -1
}

func reconcileRuns(recs []diskledger.Record, grace time.Duration) ([]diskledger.Record, int) {
	// Collect a single inventory, only for older runs with unexplained growth.
	owners := sync.OnceValue(observeOwners)
	unknown := make(map[string]bool)
	leaks := diskledger.Reconcile(diskledger.OpenEntries(recs), func(id string) bool {
		switch owners()[id] {
		case "stopped", "archived":
			return false
		case "active":
			return true
		default:
			unknown[id] = true
			return true
		}
	}, grace)
	// Runs that closed normally but left bytes behind are the common leak,
	// and only their close records show it; open-entry reconciliation alone
	// would report them as healthy.
	leaks = append(leaks, diskledger.ClosedLeaks(recs)...)

	return leaks, len(unknown)
}

// observeOwners uses the stable session ID from AGM. Absence from a filtered
// or paginated view does not prove that an owner stopped.
func observeOwners() map[string]string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	states := make(map[string]string)
	for offset := 0; ; offset += ownerPageSize {
		rows, err := readOwnerPage(ctx, offset)
		if err != nil {
			// Missing pages could hide a second, conflicting observation.
			return nil
		}
		for _, row := range rows {
			if row.ID == "" {
				continue
			}
			if _, exists := states[row.ID]; exists {
				states[row.ID] = "unknown"
			} else {
				states[row.ID] = row.Status
			}
		}
		if len(rows) < ownerPageSize {
			return states
		}
	}
}

const ownerPageSize = 1000

type ownerObservation struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// AGM's total counts only this page. A short page ends the inventory.
func readOwnerPage(ctx context.Context, offset int) ([]ownerObservation, error) {
	cmd := exec.CommandContext(ctx, "agm", "session", "list", "--all", "--json", "--fields", "id,status",
		"--stable-order", "--limit", strconv.Itoa(ownerPageSize), "--offset", strconv.Itoa(offset))
	cmd.WaitDelay = time.Second
	data, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	var list struct {
		Sessions []ownerObservation `json:"sessions"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, err
	}
	if list.Sessions == nil || len(list.Sessions) > ownerPageSize {
		return nil, fmt.Errorf("invalid AGM session page at offset %d", offset)
	}
	return list.Sessions, nil
}

// exitFor maps a health verdict to the health-binary exit contract.
func exitFor(h diskledger.ReclaimHealth, leaks []diskledger.Record) int {
	switch {
	case h.Status == diskledger.StatusSilentGC:
		// The collector is collecting nothing while roots are over budget.
		// This is the condition that hid a 44 GiB leak behind "Status: OK".
		return exitDown
	case h.Status == diskledger.StatusPressure, h.Status == diskledger.StatusUnknown, len(leaks) > 0:
		return exitDegraded
	default:
		return exitHealthy
	}
}

func writeText(w io.Writer, rep report) {
	fmt.Fprintln(w, "disk-ledger report")
	sorted := append([]diskledger.RootVerdict(nil), rep.Roots...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].AllocatedBytes > sorted[j].AllocatedBytes })
	for _, r := range sorted {
		state := "ok"
		switch {
		case r.Partial:
			state = "partial"
		case r.Missing:
			state = "absent"
		case r.OverBudget:
			state = fmt.Sprintf("OVER by %s", gib(r.OverBy()))
		}
		fmt.Fprintf(w, "  %-16s %10s  [budget %8s]  %s\n", r.Name, gib(r.AllocatedBytes), gib(r.BudgetBytes), state)
	}
	for _, root := range rep.Health.OverBudget {
		if n, ok := rep.Health.ReclaimedByRoot[root.Name]; ok {
			fmt.Fprintf(w, "  %s reclaimed in %s: %d bytes\n", root.Name, rep.Health.Window, n)
		} else {
			fmt.Fprintf(w, "  %s reclaim in %s: unobserved\n", root.Name, rep.Health.Window)
		}
	}
	if rep.UnverifiedOwners > 0 {
		fmt.Fprintf(w, "  owners with unknown liveness: %d\n", rep.UnverifiedOwners)
	}
	for _, rec := range rep.UnverifiedGrowth {
		fmt.Fprintf(w, "  unknown growth for %s: %s\n", rec.RunID, rec.Path)
	}
	if len(rep.Leaks) > 0 {
		fmt.Fprintf(w, "  attributable leaks: %d run(s), %s\n", len(rep.Leaks), gib(rep.LeakedBytes))
		for _, l := range rep.Leaks {
			fmt.Fprintf(w, "    %-24s owner=%-24s %8s  %s\n", l.RunID, l.Owner, gib(l.LeakedBytes), l.Path)
		}
	}
	fmt.Fprintf(w, "\nStatus: %s", rep.status())
	if rep.Health.Detail != "" {
		fmt.Fprintf(w, " (%s)", rep.Health.Detail)
	}
	fmt.Fprintln(w)
}

func (rep report) status() string {
	if rep.Health.Status == diskledger.StatusOK {
		if rep.UnverifiedOwners > 0 || len(rep.UnverifiedGrowth) > 0 {
			return "unknown"
		}
		if len(rep.Leaks) > 0 {
			return "leaks"
		}
	}
	return string(rep.Health.Status)
}

func gib(b int64) string {
	if b == 0 {
		return "0"
	}
	return fmt.Sprintf("%.1f GiB", float64(b)/(1<<30))
}

func reclaimEvidence(budgets []diskledger.RootBudget, name string, n int64) (map[string]int64, error) {
	if name == "" && n == -1 {
		return nil, nil
	}
	for _, root := range budgets {
		if name == root.Name && n >= 0 {
			return map[string]int64{name: n}, nil
		}
	}
	return nil, fmt.Errorf("supply both a tracked --reclaim-root and nonnegative --bytes-reclaimed")
}

func writeHeartbeat(path string, rep report) error {
	path, err := diskledger.ResolveFilePath(path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	fields := map[string]any{
		"at":                 rep.At,
		"exit":               rep.Exit,
		"status":             rep.status(),
		"unverified_owners":  rep.UnverifiedOwners,
		"unverified_growth":  len(rep.UnverifiedGrowth),
		"leaked_bytes_total": rep.LeakedBytes,
	}
	if rep.Exit == exitHealthy {
		fields["healthy_at"] = rep.At
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	return fileutil.AtomicWrite(path, append(data, '\n'), 0o600)
}
