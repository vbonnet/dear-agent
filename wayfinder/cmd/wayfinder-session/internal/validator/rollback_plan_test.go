package validator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

const goodRollback = `## Rollback

Revert the merge commit; the migration is additive so no data step is needed.
Trigger: revert if the error rate on /checkout exceeds 1% for ten minutes after deploy.
`

func buildDeliverable(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "BUILD-evidence.md"), []byte("# BUILD evidence\n\n## Tests\n\ngo test ./... passed.\n\n"+content), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func risk(level string) *status.StatusV2 {
	return &status.StatusV2{SchemaVersion: status.SchemaVersion, RiskLevel: level}
}

func TestRollbackPlan_RequiredForCriticalRisk(t *testing.T) {
	for _, level := range []string{status.RiskLevelL, status.RiskLevelXL} {
		err := validateRollbackPlan(buildDeliverable(t, ""), risk(level))
		if err == nil || !strings.Contains(err.Error(), "no Rollback section") {
			t.Errorf("%s without rollback: want rejection, got %v", level, err)
		}
		if err := validateRollbackPlan(buildDeliverable(t, goodRollback), risk(level)); err != nil {
			t.Errorf("%s with rollback rejected: %v", level, err)
		}
	}
}

func TestRollbackPlan_NotRequiredBelowL(t *testing.T) {
	for _, level := range []string{status.RiskLevelXS, status.RiskLevelS, status.RiskLevelM} {
		if err := validateRollbackPlan(buildDeliverable(t, ""), risk(level)); err != nil {
			t.Errorf("%s rejected without rollback: %v", level, err)
		}
	}
}

func TestRollbackPlan_ThinSectionRejected(t *testing.T) {
	err := validateRollbackPlan(buildDeliverable(t, "## Rollback\n\nRevert it.\n\n## Notes\n\n"+strings.Repeat("filler ", 40)), risk(status.RiskLevelL))
	if err == nil || !strings.Contains(err.Error(), "too thin (2 words") {
		t.Fatalf("want thin-section rejection that ignores the next section, got %v", err)
	}
}

func TestRollbackPlan_SubsectionsCount(t *testing.T) {
	content := "## Rollback plan\n\n### How\n\nRevert the merge commit and redeploy the previous tag.\n\n### Trigger\n\nRevert when checkout errors pass 1% for ten minutes.\n"
	if err := validateRollbackPlan(buildDeliverable(t, content), risk(status.RiskLevelXL)); err != nil {
		t.Errorf("rollback split into subsections rejected: %v", err)
	}
}

func TestRollbackPlan_FencedCommentsAreNotHeadings(t *testing.T) {
	content := "## Rollback\n\n```sh\n# Restore previous release\ngit revert HEAD && make deploy\n```\n\nTrigger: revert when checkout errors pass 1% for ten minutes after deploy.\n\n## Notes\n\nNothing else.\n"
	if err := validateRollbackPlan(buildDeliverable(t, content), risk(status.RiskLevelL)); err != nil {
		t.Errorf("rollback with a fenced shell comment rejected: %v", err)
	}
	words, found := rollbackSectionWords(content)
	if !found || words > 30 {
		t.Errorf("section should end at ## Notes, got found=%v words=%d", found, words)
	}
}

func TestRollbackPlan_HeadingInsideFenceIgnored(t *testing.T) {
	content := "## Example\n\n```md\n## Rollback\n" + strings.Repeat("word ", 30) + "\n```\n"
	err := validateRollbackPlan(buildDeliverable(t, content), risk(status.RiskLevelL))
	if err == nil || !strings.Contains(err.Error(), "no Rollback section") {
		t.Errorf("Rollback heading inside a code block should not count, got %v", err)
	}
}
