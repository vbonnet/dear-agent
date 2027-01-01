// Package agygate enforces AGM's resolved permission policy on AGY sessions
// that AGM launches without native prompts.
//
// AGY has no native allowlist, so AGM's auto mode used to launch it with
// --dangerously-skip-permissions and nothing else. This package keeps that
// no-prompt launch for unattended runs but routes every tool call through an
// AGM-owned PreToolUse hook that applies the same allowlist semantics as the
// Pi bridge (see piadapter). A call the policy does not allow is denied,
// because a bypassed AGY session has no interactive user to ask.
package agygate

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// policyVersion guards against a hook from one AGM build reading a policy file
// written by an incompatible build.
const policyVersion = 1

// Policy is the per-session record the hook reads on every tool call.
type Policy struct {
	Version int      `json:"version"`
	Session string   `json:"session"`
	Mode    string   `json:"mode"`
	Gated   bool     `json:"gated"`
	Allow   []string `json:"allow"`
}

// ErrPolicyMissing reports that AGM wrote no gate policy for a session.
var ErrPolicyMissing = errors.New("agy permission gate policy is missing")

// BypassMode reports whether AGM launches AGY with
// --dangerously-skip-permissions for mode. Every such launch must be gated.
func BypassMode(mode string) bool {
	switch mode {
	case "auto", "dangerously-skip-permissions":
		return true
	default:
		return false
	}
}

// OneShotAllow is the allowlist for an AGY run that answers one prompt. With
// the files every gated session may read, it covers research and review, and
// leaves out writing and running commands.
var OneShotAllow = []string{"WebFetch(*)", "WebSearch(*)"}

// SessionEnv names the gated session to the hook. Only AGM's own AGY launch
// sets it. AGM_SESSION_NAME cannot serve: every harness AGM starts carries it,
// so an AGY someone runs from inside a Claude or Codex session would look like
// a gated session whose policy is missing.
const SessionEnv = "AGM_AGY_GATE_SESSION"

// rootEnv overrides where the gate policies live.
const rootEnv = "AGM_AGY_GATE_ROOT"

// InstallRoot is RootIn for a caller that writes there: tests must name a root,
// so that none of them writes under the real home.
func InstallRoot(getenv func(string) string) (string, error) {
	if getenv(rootEnv) == "" && testing.Testing() {
		return "", errors.New("tests must set AGM_AGY_GATE_ROOT; refusing to write AGY gate policies under the real home")
	}
	return RootIn(getenv)
}

// RootIn resolves the policy root in the environment AGY will run with, which
// is where the hook looks for it.
func RootIn(getenv func(string) string) (string, error) {
	if root := getenv(rootEnv); root != "" {
		return absoluteOverride(rootEnv, root)
	}
	home := getenv("HOME")
	if home == "" {
		return "", errors.New("cannot locate the AGM permission policy (HOME is unset)")
	}
	return filepath.Join(home, ".agm", "agy"), nil
}

// absoluteOverride refuses a relative path. AGY starts in the session's
// directory, not the caller's, so it would name two different files.
func absoluteOverride(name, path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%s must be an absolute path, got %q", name, path)
	}
	return path, nil
}

// PolicyPath returns the owner-only policy path for one AGM session name.
// The name is hashed so it never has to be a safe file name.
func PolicyPath(root, sessionName string) string {
	digest := sha256.Sum256([]byte(sessionName))
	return filepath.Join(root, fmt.Sprintf("gate-%x.json", digest[:16]))
}

// EnsurePolicy atomically writes the gate policy for one session launch.
// It is written for every AGM-launched AGY session, gated or not, so the hook
// can tell an AGM session with no policy (fail closed) from a session whose
// mode leaves authorization to AGY itself.
func EnsurePolicy(root, sessionName, mode string, allow []string) (string, error) {
	if strings.TrimSpace(sessionName) == "" {
		return "", errors.New("agy permission gate policy requires a session name")
	}
	if allow == nil {
		allow = []string{}
	}
	encoded, err := json.Marshal(Policy{
		Version: policyVersion,
		Session: sessionName,
		Mode:    mode,
		Gated:   BypassMode(mode),
		Allow:   allow,
	})
	if err != nil {
		return "", fmt.Errorf("encode AGY permission gate policy: %w", err)
	}
	abs, err := ensurePrivateDir(root)
	if err != nil {
		return "", err
	}
	path := PolicyPath(abs, sessionName)
	if err := writePrivateFile(path, encoded, nil); err != nil {
		return "", fmt.Errorf("install AGY permission gate policy: %w", err)
	}
	return path, nil
}

// LoadPolicy reads the gate policy for one session.
func LoadPolicy(root, sessionName string) (Policy, error) {
	path := PolicyPath(root, sessionName)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return Policy{}, ErrPolicyMissing
	}
	if err != nil {
		return Policy{}, fmt.Errorf("inspect AGY permission gate policy: %w", err)
	}
	if !info.Mode().IsRegular() {
		return Policy{}, fmt.Errorf("agy permission gate policy must be a regular file: %q", path)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return Policy{}, fmt.Errorf("agy permission gate policy must be owner-only: %q", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Policy{}, fmt.Errorf("read AGY permission gate policy: %w", err)
	}
	var policy Policy
	if err := json.Unmarshal(data, &policy); err != nil {
		return Policy{}, fmt.Errorf("decode AGY permission gate policy: %w", err)
	}
	if policy.Version != policyVersion {
		return Policy{}, fmt.Errorf("unsupported AGY permission gate policy version %d", policy.Version)
	}
	if policy.Session != sessionName {
		return Policy{}, fmt.Errorf("agy permission gate policy belongs to another session")
	}
	return policy, nil
}

func ensurePrivateDir(root string) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve AGY permission gate root: %w", err)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return "", fmt.Errorf("create AGY permission gate root: %w", err)
	}
	info, err := os.Lstat(abs)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("agy permission gate root must be a non-symlink directory: %q", abs)
	}
	// #nosec G302 -- an owner-only directory needs execute bits for traversal.
	if err := os.Chmod(abs, 0o700); err != nil {
		return "", fmt.Errorf("protect AGY permission gate root: %w", err)
	}
	return abs, nil
}

// writePrivateFile replaces path atomically through a temp file in the same
// directory, so a concurrent reader sees the old or the new bytes, never a mix.
// An error from beforeRename, which may be nil, calls the replacement off.
func writePrivateFile(path string, data []byte, beforeRename func() error) error {
	if info, err := os.Lstat(path); err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
		return fmt.Errorf("target must be a regular file: %q", path)
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".agm-agy-gate-*")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer func() { _ = os.Remove(tempPath) }()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if beforeRename != nil {
		if err := beforeRename(); err != nil {
			return err
		}
	}
	return os.Rename(tempPath, path)
}
