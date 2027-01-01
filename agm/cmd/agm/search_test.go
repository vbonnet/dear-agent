package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/config"
	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

func TestSearchReadsArchivedSessionsFromStorage(t *testing.T) {
	home := t.TempDir()
	dbPath := filepath.Join(home, "agm.db")
	t.Setenv("HOME", home)
	t.Setenv("AGM_DB_PATH", dbPath)
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	originalCfg := cfg
	t.Cleanup(func() { cfg = originalCfg })
	cfg = &config.Config{SessionsDir: filepath.Join(home, "sessions")}

	historyDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(historyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"sessionId":"conversation-1","project":"/work/api","timestamp":1708387200000,"display":"fix the login test"}`
	if err := os.WriteFile(filepath.Join(historyDir, "history.jsonl"), []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := runSearch(searchCmd, []string{"login"}); err != nil {
		t.Fatalf("search with nothing archived: %v", err)
	}

	adapter, err := dolt.NewSQLiteAdapter(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
	now := time.Now()
	if err := adapter.CreateSession(&manifest.Manifest{
		SchemaVersion: manifest.SchemaVersion,
		SessionID:     "archived-session",
		Name:          "api-login",
		Harness:       "claude-code",
		Lifecycle:     manifest.LifecycleArchived,
		CreatedAt:     now,
		UpdatedAt:     now,
		Context:       manifest.Context{Project: "/work/api"},
		Claude:        manifest.Claude{UUID: "conversation-1"},
	}); err != nil {
		t.Fatal(err)
	}

	// Without a Google Cloud project it stops right before it calls the model.
	var searchErr error
	said := captureStdout(t, func() { searchErr = runSearch(searchCmd, []string{"login"}) })
	if searchErr == nil || !strings.Contains(searchErr.Error(), "GCP project ID not configured") {
		t.Errorf("search stopped with %v before it got to the model", searchErr)
	}
	if !strings.Contains(said, "Querying AI for 1 archived sessions") {
		t.Errorf("search didn't match the archived session to its conversation:\n%s", said)
	}

	found, err := findArchivedByID(adapter, "archived-session")
	if err != nil {
		t.Fatalf("look up a search result: %v", err)
	}
	if found.Name != "api-login" {
		t.Errorf("found %q, want api-login", found.Name)
	}
}
