package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vbonnet/dear-agent/agm/internal/readiness"
)

// A missing store and a missing session in a working store must both leave
// a consumable signal. A fresh SQLite filename creates a working database.
func TestAssociateSpawnedClaudeSession_WritesReadyFileWithoutStorage(t *testing.T) {
	t.Setenv("AGM_STATE_DIR", t.TempDir())
	t.Setenv("AGM_SESSIONS_DIR", t.TempDir())
	t.Setenv("AGM_DB_PATH", t.TempDir()) // A directory cannot be opened as a SQLite file.
	if db, err := getStorage(); err == nil {
		_ = db.Close()
		t.Fatal("fixture unexpectedly opened a database")
	}

	const name = "store-unavailable"
	associateSpawnedClaudeSession(name)
	require.NoError(t, readiness.WaitForReady(name, 2*time.Second))
}

func TestAssociateSpawnedClaudeSession_ReadyFileIsParseable(t *testing.T) {
	t.Setenv("AGM_STATE_DIR", t.TempDir())
	t.Setenv("AGM_SESSIONS_DIR", t.TempDir())
	t.Setenv("AGM_DB_PATH", filepath.Join(t.TempDir(), "empty.db"))
	db, err := getStorage()
	require.NoError(t, err)
	require.NoError(t, db.Close())

	const name = "missing-manifest"
	associateSpawnedClaudeSession(name)
	require.NoError(t, readiness.WaitForReady(name, 2*time.Second))
}

// TestReadyFileCreation verifies the underlying ready-file primitive used by the
// deterministic association path (readiness.CreateReadyFile → WaitForReady).
func TestReadyFileCreation(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("AGM_STATE_DIR", stateDir)

	sessionName := "test-ready-file-" + time.Now().Format("150405.000000")
	manifestPath := filepath.Join(t.TempDir(), "manifest.yaml")

	err := readiness.CreateReadyFile(sessionName, manifestPath)
	require.NoError(t, err, "Should create ready-file")

	readyFile := filepath.Join(stateDir, "ready-"+sessionName)
	_, err = os.Stat(readyFile)
	assert.NoError(t, err, "Ready-file should exist")

	err = readiness.WaitForReady(sessionName, 5*time.Second)
	assert.NoError(t, err, "WaitForReady should succeed when file exists")
}
