package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultHealthReportChecksCurrentKnowledgeBase(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	report, err := os.CreateTemp(t.TempDir(), "health-*.json")
	if err != nil {
		t.Fatal(err)
	}
	defer report.Close()
	original := os.Stdout
	os.Stdout = report
	defer func() { os.Stdout = original }()
	if err := run([]string{"--json"}); err != nil {
		t.Fatal(err)
	}
	if _, err := report.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Repos []struct{ Path string }
	}
	if err := json.NewDecoder(report).Decode(&result); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, repo := range result.Repos {
		switch repo.Path {
		case filepath.Join(home, "src", "engram-kb"):
			t.Error("health report still checks the old knowledge base")
		case filepath.Join(home, "src", "dear-agent-kb"):
			found = true
		}
	}
	if !found {
		t.Error("health report missed the new knowledge base")
	}
}
