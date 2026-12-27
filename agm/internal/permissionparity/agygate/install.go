package agygate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/shellquote"
)

// hookName is AGM's own entry in AGY's hooks file, which is a map of named
// hooks. AGM only ever writes this entry.
const hookName = "agm-permission-gate"

// hookTimeoutSeconds is generous because AGY runs the tool when a user hook
// times out.
const hookTimeoutSeconds = 60

const hooksFileEnv = "AGM_AGY_HOOKS_FILE"

// InstallHooksPath is UserHooksPathIn for a caller that edits the file: tests
// must name one, so that none of them edits the real hooks.
func InstallHooksPath(getenv func(string) string) (string, error) {
	if getenv(hooksFileEnv) == "" && testing.Testing() {
		return "", errors.New("tests must set AGM_AGY_HOOKS_FILE; refusing to edit the real AGY hooks file")
	}
	return UserHooksPathIn(getenv)
}

// UserHooksPathIn resolves AGY's user-level hooks file in the environment AGY
// will run with, because AGY finds the file through its own HOME.
func UserHooksPathIn(getenv func(string) string) (string, error) {
	return hooksPath(getenv, testing.Testing())
}

// hooksPath honors AGM_AGY_HOOKS_FILE in a test binary only. AGY has no
// setting that moves its hooks file, so anywhere else AGM would register and
// check a gate that AGY never loads.
func hooksPath(getenv func(string) string, testBinary bool) (string, error) {
	if path := getenv(hooksFileEnv); path != "" && testBinary {
		return absoluteOverride(hooksFileEnv, path)
	}
	home := getenv("HOME")
	if home == "" {
		return "", errors.New("cannot locate AGY's hooks file (HOME is unset)")
	}
	return filepath.Join(home, ".gemini", "config", "hooks.json"), nil
}

// HookCommand is the exact command AGM registers for executable.
func HookCommand(executable string) string {
	return shellquote.Quote(executable) + " " + HookProtocol
}

// gateEntry is the named hook AGM registers for executable. Its position does
// not matter: AGY runs every matching hook and any deny wins.
func gateEntry(executable string) map[string]any {
	return map[string]any{
		"enabled": true,
		"PreToolUse": []any{map[string]any{
			"matcher": "*",
			"hooks": []any{map[string]any{
				"type":    "command",
				"command": HookCommand(executable),
				"timeout": json.Number(strconv.Itoa(hookTimeoutSeconds)),
			}},
		}},
	}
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
	document[hookName] = gateEntry(executable)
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

// VerifyUserHook reports whether AGM's gate for executable is registered in
// AGY's user-level hooks file exactly as EnsureUserHook writes it, so an entry
// that was disabled, narrowed or pointed elsewhere does not pass.
func VerifyUserHook(hooksFile, executable string) error {
	document, err := readHooksDocument(hooksFile)
	if err != nil {
		return err
	}
	entry, ok := document[hookName]
	if !ok {
		return errors.New("agm permission gate is not registered in AGY's user hooks")
	}
	if !reflect.DeepEqual(entry, any(gateEntry(executable))) {
		return fmt.Errorf("agm permission gate entry %q was changed or belongs to another agm binary", hookName)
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
	// Keep every number as it is written. As a float64, a large id in someone
	// else's hook would be saved back rounded.
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var document map[string]any
	err = decoder.Decode(&document)
	if err == nil {
		if _, more := decoder.Token(); !errors.Is(more, io.EOF) {
			err = errors.New("text after the first object")
		}
	}
	if err != nil {
		return nil, fmt.Errorf("agy hooks file %q is not valid JSON: %w", hooksFile, err)
	}
	if document == nil {
		document = map[string]any{}
	}
	return document, nil
}
