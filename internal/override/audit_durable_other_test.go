//go:build !unix

package override

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// On targets without advisory locking and directory sync, an audited bypass
// must be refused rather than allowed without a durable record.
func TestRequireAuditedRefusesWhereDurableAuditIsUnsupported(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "audit")
	t.Setenv("OVERRIDE_AUDIT_DIR", dir)
	g := Guard{
		Tool: "agm send-compact", Flag: "--force", Gate: "anti-loop guard", Risk: RiskP0,
		Judge: allowAllJudge{},
	}

	err := RequireAudited(context.Background(), g, "host recovery requires one governed compaction")
	if !errors.Is(err, errDurableAuditUnsupported) {
		t.Fatalf("RequireAudited() error = %v, want %v", err, errDurableAuditUnsupported)
	}
	data, readErr := os.ReadFile(filepath.Join(dir, "override-audit.jsonl"))
	if readErr == nil && len(data) != 0 {
		t.Fatalf("audit file holds %q after a refused bypass, want no record", data)
	}
}
