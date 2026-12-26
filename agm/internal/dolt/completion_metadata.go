package dolt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

// WorkerResultStore records a worker's submitted result without rewriting the
// rest of the session record, so a submission cannot undo a state or output
// capture another process wrote in the meantime.
type WorkerResultStore interface {
	RecordWorkerResult(ctx context.Context, sessionID string, result *manifest.WorkerResult) error
}

var _ WorkerResultStore = (*Adapter)(nil)
var _ WorkerResultStore = (*MockAdapter)(nil)

const workerResultKey = "worker_result"

// addCompletionMetadata serializes what a finished task leaves behind: the
// terminal tail and the worker's typed result.
func addCompletionMetadata(metadata map[string]any, session *manifest.Manifest) {
	if session.FinalOutput != "" {
		metadata["final_output"] = session.FinalOutput
		if !session.FinalOutputAt.IsZero() {
			metadata["final_output_at"] = session.FinalOutputAt.UTC().Format(time.RFC3339Nano)
		}
	}
	if session.WorkerResult != nil {
		metadata[workerResultKey] = session.WorkerResult
	}
}

func applyCompletionMetadata(session *manifest.Manifest, metadata map[string]any) {
	if finalOutput, ok := metadata["final_output"].(string); ok {
		session.FinalOutput = finalOutput
		if raw, ok := metadata["final_output_at"].(string); ok {
			if at, err := time.Parse(time.RFC3339Nano, raw); err == nil {
				session.FinalOutputAt = at
			}
		}
	}
	session.WorkerResult = decodeWorkerResult(metadata)
}

// decodeWorkerResult returns nil for an absent or unreadable result. An
// unreadable one must not make the whole session record unloadable; readers
// then fall back to the terminal tail.
func decodeWorkerResult(metadata map[string]any) *manifest.WorkerResult {
	raw, ok := metadata[workerResultKey].(map[string]any)
	if !ok {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var result manifest.WorkerResult
	if err := json.Unmarshal(data, &result); err != nil {
		return nil
	}
	return &result
}

// storedResultText is the row's worker result as text, empty without one. It
// has one form per stored value, so two readings show whether the result has changed.
func (a *Adapter) storedResultText() string {
	if a.IsTestStore() {
		// SQLite keeps metadata as text or bytes and has no JSON column type.
		return "COALESCE(json_extract(NULLIF(CAST(metadata AS TEXT), ''), '$." + workerResultKey + "'), '')"
	}
	return "COALESCE(CAST(JSON_EXTRACT(metadata, '$." + workerResultKey + "') AS CHAR), '')"
}

// metadataKeepingNewerResult is the value a whole-record update gives metadata.
// Its arguments are the result text that reconcileStoredSession returned and the
// new metadata twice. When the row's result has changed since that call, by a
// submission or by a completion's stamp, the changed one wins, so the update
// cannot undo it, however the two overlap.
func (a *Adapter) metadataKeepingNewerResult() string {
	stored := a.storedResultText()
	if a.IsTestStore() {
		return "CASE WHEN " + stored + " = ? THEN json(?) ELSE json_set(json(?), '$." + workerResultKey + "', json(" + stored + ")) END"
	}
	return "CASE WHEN " + stored + " = ? THEN CAST(? AS JSON) ELSE JSON_SET(CAST(? AS JSON), '$." + workerResultKey +
		"', JSON_EXTRACT(metadata, '$." + workerResultKey + "')) END"
}

// RecordWorkerResult replaces the session's result in one statement.
func (a *Adapter) RecordWorkerResult(ctx context.Context, sessionID string, result *manifest.WorkerResult) error {
	if sessionID == "" {
		return errors.New("session_id cannot be empty")
	}
	if result == nil {
		return errors.New("worker result cannot be nil")
	}
	if err := a.ApplyMigrations(); err != nil {
		return fmt.Errorf("failed to apply migrations: %w", err)
	}
	data, err := json.Marshal(result)
	if err != nil {
		return fmt.Errorf("marshal worker result: %w", err)
	}

	set := "JSON_SET(COALESCE(metadata, JSON_OBJECT()), ?, CAST(? AS JSON))"
	if a.IsTestStore() {
		// SQLite keeps metadata as text and has no JSON column type to cast to.
		set = "json_set(COALESCE(CAST(metadata AS TEXT), '{}'), ?, json(?))"
	}
	updated, err := a.conn.ExecContext(ctx,
		"UPDATE agm_sessions SET updated_at = ?, metadata = "+set+" WHERE id = ? AND workspace = ?",
		time.Now(), "$."+workerResultKey, string(data), sessionID, a.workspace)
	if err != nil {
		return fmt.Errorf("record worker result: %w", err)
	}
	rows, err := updated.RowsAffected()
	if err != nil {
		return fmt.Errorf("get recorded worker result rows affected: %w", err)
	}
	if rows == 0 {
		return fmt.Errorf("session not found: %s", sessionID)
	}
	return nil
}

// RecordWorkerResult replaces the session's result in memory.
func (m *MockAdapter) RecordWorkerResult(_ context.Context, sessionID string, result *manifest.WorkerResult) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("adapter is closed")
	}
	session, ok := m.sessions[sessionID]
	if !ok {
		return fmt.Errorf("session not found: %s", sessionID)
	}
	session.WorkerResult = result.Clone()
	session.UpdatedAt = time.Now()
	return nil
}
