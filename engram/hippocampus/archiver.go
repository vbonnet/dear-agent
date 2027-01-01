package hippocampus

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// archiveSession saves full session history for reference.
//
// Phase 5 V1: Simple file write.
// Phase 5 V2+: Compressed archives, metadata tracking.
func (h *Hippocampus) archiveSession(sessionID string, history string) (string, error) {
	// Create archive path
	archiveDir := filepath.Join(h.archiveDir, "../archive/sessions")
	archivePath := filepath.Join(archiveDir, fmt.Sprintf("%s-full.jsonl", sessionID))

	// Ensure directory exists
	if err := os.MkdirAll(archiveDir, 0o700); err != nil {
		return "", fmt.Errorf("failed to create archive directory: %w", err)
	}

	return writeNew(archivePath, history)
}

// Keep the conventional name for the first write. Never truncate a
// previous session when the same ID or timestamp occurs again.
func writeNew(path, content string) (string, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		ext := filepath.Ext(path)
		f, err = os.CreateTemp(filepath.Dir(path), strings.TrimSuffix(filepath.Base(path), ext)+"-*"+ext)
	}
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(content)
	if err = errors.Join(err, f.Close()); err != nil {
		return "", errors.Join(err, os.Remove(f.Name()))
	}
	return f.Name(), nil
}
