package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/config"
	"github.com/vbonnet/dear-agent/agm/internal/dolt"
	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

func TestDeleteArchivedSession(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	originalCfg := cfg
	t.Cleanup(func() { cfg = originalCfg })
	cfg = &config.Config{SessionsDir: filepath.Join(home, "sessions")}

	adapter, err := dolt.NewSQLiteAdapter(filepath.Join(home, "agm.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adapter.Close() })

	relocated := func(id string) string { return filepath.Join(cfg.SessionsDir, ".archive-old-format", id) }
	old := time.Now().AddDate(0, 0, -120)
	archive := func(id string) *manifest.Manifest {
		t.Helper()
		if err := adapter.CreateSession(&manifest.Manifest{
			SchemaVersion: manifest.SchemaVersion,
			SessionID:     id,
			Name:          "api",
			Harness:       "claude-code",
			Lifecycle:     manifest.LifecycleArchived,
			CreatedAt:     old,
			UpdatedAt:     old,
			Context:       manifest.Context{Project: home},
		}); err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{getSessionDir(id), relocated(id)} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		stored, err := adapter.GetSession(id)
		if err != nil {
			t.Fatal(err)
		}
		return stored
	}
	remaining := func() map[string]bool {
		t.Helper()
		sessions, err := adapter.ListSessions(nil)
		if err != nil {
			t.Fatal(err)
		}
		ids := map[string]bool{}
		for _, m := range sessions {
			ids[m.SessionID] = true
		}
		return ids
	}

	chosen, kept, restored := archive("chosen"), archive("kept"), archive("restored")

	if err := deleteArchivedSession(adapter, chosen); err != nil {
		t.Fatalf("delete the chosen session: %v", err)
	}
	if got := remaining(); got[chosen.SessionID] || !got[kept.SessionID] {
		t.Errorf("sessions left = %v, want the chosen one gone and its namesake kept", got)
	}
	for _, dir := range []string{getSessionDir(chosen.SessionID), relocated(chosen.SessionID)} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("the chosen session still has files in %s: %v", dir, err)
		}
	}
	for _, dir := range []string{getSessionDir(kept.SessionID), relocated(kept.SessionID)} {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("its namesake lost its files: %v", err)
		}
	}

	current, err := adapter.GetSession(restored.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	current.Lifecycle = ""
	if err := adapter.UpdateSession(current); err != nil {
		t.Fatal(err)
	}
	if err := deleteArchivedSession(adapter, restored); err == nil {
		t.Error("deleted a session that was restored after it was chosen")
	}
	if !remaining()[restored.SessionID] {
		t.Error("a session restored after it was chosen lost its record")
	}
}
