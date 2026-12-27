package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/vbonnet/dear-agent/agm/internal/ops"
)

// A mount whose byte count overflowed keeps zero counters for JSON consumers.
// The human dashboard must say it was not measured rather than render those
// zeros as a valid, empty disk.
func TestOrchestratorDashboardMarksUnmeasuredDisk(t *testing.T) {
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	printOrchestratorDashboardTable(cmd, &ops.OrchestratorDashboardResult{
		Resources: ops.ResourceMetrics{Disk: []ops.DiskMetrics{{
			Mount:       "/data",
			OverflowErr: "block count overflow",
		}}},
	})
	got := out.String()
	if !strings.Contains(got, "Disk:  unavailable at /data (block count overflow)") {
		t.Fatalf("dashboard did not mark the unmeasured disk:\n%s", got)
	}
	if strings.Contains(got, "0.0/0.0 GB") {
		t.Fatalf("dashboard rendered zero counters as a measurement:\n%s", got)
	}
}
