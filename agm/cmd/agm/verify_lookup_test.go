package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

// Exercise both verify modes through the storage contract. A name miss from
// the real SQLite adapter is not itself an error.
func TestVerifyWorkerSessionLookup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGM_DB_PATH", filepath.Join(home, "agm.db"))
	store, err := getStorage()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	m := &manifest.Manifest{
		SchemaVersion: manifest.SchemaVersion, SessionID: "worker-id", Name: "worker-name",
		Harness: "codex-cli", Workspace: "test", IsTest: true,
		Context: manifest.Context{Project: home}, Tmux: manifest.Tmux{SessionName: "worker-name"},
	}
	if err := store.CreateSession(m); err != nil {
		t.Fatal(err)
	}
	archived := *m
	archived.SessionID, archived.Name, archived.Tmux.SessionName = "old-id", "old-name", "old-name"
	archived.Lifecycle = manifest.LifecycleArchived
	if err := store.CreateSession(&archived); err != nil {
		t.Fatal(err)
	}
	runGit(t, home, "init", "--initial-branch=main")
	runGit(t, home, "config", "user.name", "Test")
	runGit(t, home, "config", "user.email", "test@example.invalid")
	runGit(t, home, "commit", "--allow-empty", "-m", "seed")
	runGit(t, home, "checkout", "-b", "agm/"+m.SessionID)
	runGit(t, home, "commit", "--allow-empty", "-m", "worker output")

	oldQuality, oldConfig, oldTrust := verifyQualityGate, verifyQualityConfigPath, verifyRecordTrust
	t.Cleanup(func() {
		verifyQualityGate, verifyQualityConfigPath, verifyRecordTrust = oldQuality, oldConfig, oldTrust
	})
	verifyRecordTrust = false
	verifyQualityConfigPath = filepath.Join(home, "gates.yaml")
	if err := os.WriteFile(verifyQualityConfigPath, []byte("gates:\n  - name: clean\n    check: git diff --exit-code\n    expect_exit: 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"commits", "quality-gate"} {
		t.Run(mode, func(t *testing.T) {
			verifyQualityGate = mode == "quality-gate"
			for _, key := range []string{m.Name, m.SessionID, "missing-worker", archived.SessionID, archived.Name} {
				t.Run(key, func(t *testing.T) {
					err := runVerifyWorker(verifyWorkerCmd, []string{key})
					if key != m.Name && key != m.SessionID {
						if err == nil || !strings.Contains(err.Error(), key) {
							t.Fatalf("wanted a lookup error naming %q, got %v", key, err)
						}
					} else if err != nil {
						t.Fatalf("verify %q: %v", key, err)
					}
				})
			}
		})
	}
}
