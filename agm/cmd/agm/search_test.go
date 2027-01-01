package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/config"
	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/history"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
	"github.com/vbonnet/dear-agent/agm/internal/session"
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
	for _, archived := range []struct{ id, name, conversation string }{
		{"archived-session", "api-login", "conversation-1"},
		{"older-session", "api-tests", ""},
	} {
		if err := adapter.CreateSession(&manifest.Manifest{
			SchemaVersion: manifest.SchemaVersion,
			SessionID:     archived.id,
			Name:          archived.name,
			Harness:       "claude-code",
			Lifecycle:     manifest.LifecycleArchived,
			CreatedAt:     now,
			UpdatedAt:     now,
			Context:       manifest.Context{Project: "/work/api"},
			Claude:        manifest.Claude{UUID: archived.conversation},
		}); err != nil {
			t.Fatal(err)
		}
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

	// Each match has to lead back to its session by the ID that the model gets.
	archived, err := session.FindArchived(cfg.SessionsDir, "*", adapter)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, match := range buildSearchMetadata([]*history.SessionHistory{
		{SessionID: "conversation-1"}, {SessionID: "older-session"}, {SessionID: "still-active"},
	}, archived) {
		found, err := findArchivedByID(adapter, match.SessionID)
		if err != nil {
			t.Fatalf("look up the match %q: %v", match.SessionID, err)
		}
		names = append(names, found.Name)
	}
	if want := []string{"api-login", "api-tests"}; !slices.Equal(names, want) {
		t.Errorf("matches lead to %v, want %v", names, want)
	}
}
