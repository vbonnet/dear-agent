package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultWikiIndexAndExplicitOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	legacy := filepath.Join(home, "src", "engram-kb")
	current := filepath.Join(home, "src", "dear-agent-kb")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	restoreCommandTreeFlagsForTest(t, rootCmd)
	if err := runWikiIndex(wikiIndexCmd, nil); err == nil {
		t.Fatal("index must fail when only the old knowledge base exists")
	}

	override := t.TempDir()
	for _, root := range []string{current, override} {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
		if root == override {
			if err := wikiCmd.PersistentFlags().Set("kb", override); err != nil {
				t.Fatal(err)
			}
		}
		if err := runWikiIndex(wikiIndexCmd, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(root, "index.md")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(legacy, "index.md")); !os.IsNotExist(err) {
		t.Fatalf("old knowledge base was touched: %v", err)
	}
}
