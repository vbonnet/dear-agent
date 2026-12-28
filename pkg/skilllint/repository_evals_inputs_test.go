package skilllint_test

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckEveryInputList(t *testing.T) {
	dir := filepath.Join(skillsDir, "hill-climb-judgment", "evals", "drops-merges-that-were-not-the-owners")
	const prompt = "Input files: prs.jsonl, absent.txt\nInput files: missing.json\n"
	err := checkInputFiles(t, dir, prompt, "place-files.sh")
	if err == nil || !strings.Contains(err.Error(), "absent.txt") || !strings.Contains(err.Error(), "missing.json") || strings.Contains(err.Error(), "prs.jsonl") {
		t.Fatalf("want only the missing files from both input lists, got %v", err)
	}
}
