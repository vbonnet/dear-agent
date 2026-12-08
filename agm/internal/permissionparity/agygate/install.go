package agygate

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/shellquote"
)

// hookStatusMessage identifies AGM's entry in AGY's user-level hooks file.
const hookStatusMessage = "Checking AGM permission policy"

// UserHooksPath returns AGY's user-level hooks file. AGM_AGY_HOOKS_FILE
// overrides it for tests and for an AGY install that keeps hooks elsewhere.
func UserHooksPath() (string, error) {
	if path := os.Getenv("AGM_AGY_HOOKS_FILE"); path != "" {
		return path, nil
	}
	if testing.Testing() {
		return "", errors.New("tests must set AGM_AGY_HOOKS_FILE; refusing to edit the real AGY hooks file")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home for AGY hooks: %w", err)
	}
	return filepath.Join(home, ".gemini", "config", "hooks.json"), nil
}

// HookCommand is the exact command AGM registers for executable.
func HookCommand(executable string) string {
	return shellquote.Quote(executable) + " " + HookProtocol
}

// EnsureUserHook registers AGM's PreToolUse gate in AGY's user-level hooks
// file, keeping every other entry. It is idempotent and replaces an AGM entry
// that points at an older agm binary.
func EnsureUserHook(hooksFile, executable string) error {
	if !filepath.IsAbs(executable) {
		return fmt.Errorf("agy permission gate needs an absolute agm path, got %q", executable)
	}
	document, err := readHooksDocument(hooksFile)
	if err != nil {
		return err
	}
	hooks, ok := document["hooks"].(map[string]any)
	if !ok {
		if document["hooks"] != nil {
			return fmt.Errorf("agy hooks file %q has a non-object \"hooks\" field", hooksFile)
		}
		hooks = map[string]any{}
	}
	existing, _ := hooks["PreToolUse"].([]any)
	if hooks["PreToolUse"] != nil && existing == nil {
		return fmt.Errorf("agy hooks file %q has a non-list PreToolUse field", hooksFile)
	}
	want := HookCommand(executable)
	kept := make([]any, 0, len(existing)+1)
	for _, group := range existing {
		if isAGMGateGroup(group) {
			continue
		}
		kept = append(kept, group)
	}
	// The gate goes first so a later hook cannot run side effects for a call
	// the gate would block.
	gate := map[string]any{
		"hooks": []any{map[string]any{
			"type":          "command",
			"command":       want,
			"statusMessage": hookStatusMessage,
			"timeout":       10,
		}},
	}
	hooks["PreToolUse"] = append([]any{gate}, kept...)
	document["hooks"] = hooks
	encoded, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return fmt.Errorf("encode AGY hooks file: %w", err)
	}
	encoded = append(encoded, '\n')
	if current, readErr := os.ReadFile(hooksFile); readErr == nil && string(current) == string(encoded) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(hooksFile), 0o700); err != nil {
		return fmt.Errorf("create AGY hooks directory: %w", err)
	}
	if err := writePrivateFile(hooksFile, encoded, 0o600); err != nil {
		return fmt.Errorf("install AGM gate in AGY hooks file: %w", err)
	}
	return nil
}

// VerifyUserHook reports whether AGM's gate for executable is the first
// PreToolUse entry in AGY's user-level hooks file.
func VerifyUserHook(hooksFile, executable string) error {
	document, err := readHooksDocument(hooksFile)
	if err != nil {
		return err
	}
	hooks, _ := document["hooks"].(map[string]any)
	groups, _ := hooks["PreToolUse"].([]any)
	if len(groups) == 0 || !isAGMGateGroup(groups[0]) {
		return errors.New("agm permission gate is not the first PreToolUse hook for AGY")
	}
	if command := gateCommand(groups[0]); command != HookCommand(executable) {
		return fmt.Errorf("agm permission gate points at %q, not this agm binary", command)
	}
	return nil
}

func readHooksDocument(hooksFile string) (map[string]any, error) {
	data, err := os.ReadFile(hooksFile)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]any{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read AGY hooks file: %w", err)
	}
	if strings.TrimSpace(string(data)) == "" {
		return map[string]any{}, nil
	}
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("agy hooks file %q is not valid JSON: %w", hooksFile, err)
	}
	if document == nil {
		document = map[string]any{}
	}
	return document, nil
}

func isAGMGateGroup(group any) bool {
	return strings.HasSuffix(gateCommand(group), " "+HookProtocol)
}

func gateCommand(group any) string {
	object, _ := group.(map[string]any)
	entries, _ := object["hooks"].([]any)
	if len(entries) != 1 {
		return ""
	}
	entry, _ := entries[0].(map[string]any)
	command, _ := entry["command"].(string)
	return command
}
