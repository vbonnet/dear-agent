package skilllint_test

import (
	"os"
	"path/filepath"
	"testing"
)

// Claude and the shared AGENTS-compatible discovery root must expose the same
// workflow. A green check on either inventory alone cannot show that both load.
func TestFeedbackSkillDiscovery(t *testing.T) {
	for _, name := range []string{"propose-process-improvement", "verify-receipts"} {
		t.Run(name, func(t *testing.T) {
			source, err := os.Stat(filepath.Join(skillsDir, name, "SKILL.md"))
			if err != nil {
				t.Fatal(err)
			}
			shared, err := os.Stat(filepath.Join("..", "..", ".agents", "skills", name, "SKILL.md"))
			if err != nil {
				t.Fatal(err)
			}
			if !source.Mode().IsRegular() || !os.SameFile(source, shared) {
				t.Fatalf("%s needs one shared skill body across discovery roots", name)
			}
		})
	}
}
