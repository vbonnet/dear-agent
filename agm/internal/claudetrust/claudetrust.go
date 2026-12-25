// Package claudetrust records Claude Code workspace trust for the exact AGM
// sandbox AGM just created, and forgets it when the sandbox is reaped.
//
// Claude Code keys workspace trust by absolute path in ~/.claude.json, and
// every AGM sandbox is a new path, so each unattended session used to stop at
// a "Do you trust this folder?" dialog nobody could answer. The path it looks
// up is not the one AGM launches it in: symlinks are resolved (on macOS a
// sandbox's "merged" directory is a symlink to "upper"), and inside a Git
// repository the key for project settings is the repository root. This package
// writes exactly that one project entry per sandbox, never anything outside
// the sandbox, and declines the sandbox's own .mcp.json servers in it so a
// cloned repository cannot start MCP servers in an unattended session and the
// approval prompt does not block it either.
package claudetrust

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"
)

// maxWriteAttempts bounds optimistic retries when Claude Code rewrites its
// config file between AGM's read and AGM's rename.
const maxWriteAttempts = 5

// ConfigPath returns the Claude Code global config file: $CLAUDE_CONFIG_DIR/
// .claude.json when that variable is set, otherwise ~/.claude.json.
// AGM_CLAUDE_CONFIG_FILE overrides both, for tests.
func ConfigPath() (string, error) {
	if path := os.Getenv("AGM_CLAUDE_CONFIG_FILE"); path != "" {
		return path, nil
	}
	if testing.Testing() {
		return "", errors.New("tests must set AGM_CLAUDE_CONFIG_FILE; refusing to edit the real Claude Code config")
	}
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, ".claude.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home for Claude Code config: %w", err)
	}
	return filepath.Join(home, ".claude.json"), nil
}

// sandboxesDirName is the directory AGM keeps every sandbox in, whatever its
// configured storage root is.
const sandboxesDirName = "sandboxes"

// requireSandboxDir refuses a path that cannot be the root of an AGM sandbox.
// The caller supplies the root from AGM's own sandbox record; this only guards
// against passing a sandbox's child, its parent or an unclean path.
func requireSandboxDir(sandboxDir string) error {
	if !filepath.IsAbs(sandboxDir) || filepath.Clean(sandboxDir) != sandboxDir {
		return fmt.Errorf("sandbox path %q must be absolute and clean", sandboxDir)
	}
	if filepath.Base(filepath.Dir(sandboxDir)) != sandboxesDirName {
		return fmt.Errorf("%q is not directly inside an AGM %q directory", sandboxDir, sandboxesDirName)
	}
	return nil
}

// projectDir returns the directory Claude Code keys a session in workDir by:
// the root of the enclosing Git repository, or workDir itself outside one. It
// never leaves the sandbox. Both paths must be resolved.
func projectDir(sandboxDir, workDir string) string {
	for dir := workDir; within(dir, sandboxDir); dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
	}
	return workDir
}

// projectMCPServers returns the server names Claude Code would pick up from
// the sandbox for a session in workDir: it reads .mcp.json there and in every
// parent directory, past the repository root. A missing file has none; an
// unreadable or malformed one is an error, since AGM cannot decline servers it
// cannot name.
func projectMCPServers(sandboxDir, workDir string) ([]string, error) {
	var names []string
	for dir := workDir; within(dir, sandboxDir); dir = filepath.Dir(dir) {
		found, err := mcpServersIn(dir)
		if err != nil {
			return nil, err
		}
		names = append(names, found...)
	}
	sort.Strings(names)
	return names, nil
}

func mcpServersIn(dir string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(dir, ".mcp.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read sandbox .mcp.json: %w", err)
	}
	var document struct {
		MCPServers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("parse sandbox .mcp.json in %q: %w", dir, err)
	}
	names := make([]string, 0, len(document.MCPServers))
	for name := range document.MCPServers {
		names = append(names, name)
	}
	return names, nil
}

// resolveInSandbox returns sandboxDir and workDir with symlinks followed. It
// refuses a workDir whose links lead out of its own sandbox, so a cloned
// repository cannot point AGM's trust at a directory AGM did not create.
func resolveInSandbox(sandboxDir, workDir string) (string, string, error) {
	if err := requireSandboxDir(sandboxDir); err != nil {
		return "", "", err
	}
	if !filepath.IsAbs(workDir) || filepath.Clean(workDir) != workDir {
		return "", "", fmt.Errorf("sandbox working directory %q must be absolute and clean", workDir)
	}
	resolvedRoot, err := filepath.EvalSymlinks(sandboxDir)
	if err != nil {
		return "", "", fmt.Errorf("resolve sandbox %q: %w", sandboxDir, err)
	}
	resolved, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		return "", "", fmt.Errorf("resolve sandbox working directory %q: %w", workDir, err)
	}
	if !within(resolved, resolvedRoot) {
		return "", "", fmt.Errorf("sandbox working directory %q resolves to %q, outside sandbox %q", workDir, resolved, sandboxDir)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", "", fmt.Errorf("sandbox working directory %q is not a directory", workDir)
	}
	return resolvedRoot, resolved, nil
}

// within reports whether path is root or below it. Both must be clean.
func within(path, root string) bool {
	return path == root || strings.HasPrefix(path, root+string(filepath.Separator))
}

// resolved returns path with symlinks followed, or path itself when it cannot
// be resolved, for lookups where a missing directory is simply untrusted.
func resolved(path string) string {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		return target
	}
	return filepath.Clean(path)
}

// TrustSandbox marks the project Claude Code will see for workDir, and nothing
// else, as trusted in Claude Code's config, and declines every server the
// sandbox's .mcp.json files declare for it. sandboxDir is the root of the
// sandbox AGM recorded for the session; workDir must be an existing directory
// inside it once symlinks are followed.
func TrustSandbox(configPath, sandboxDir, workDir string) error {
	sandboxDir, workDir, err := resolveInSandbox(sandboxDir, workDir)
	if err != nil {
		return err
	}
	declined, err := projectMCPServers(sandboxDir, workDir)
	if err != nil {
		return err
	}
	project := projectDir(sandboxDir, workDir)
	return update(configPath, func(projects map[string]any) bool {
		entry, _ := projects[project].(map[string]any)
		if entry == nil {
			entry = map[string]any{}
		}
		entry["hasTrustDialogAccepted"] = true
		entry["disabledMcpjsonServers"] = union(stringList(entry["disabledMcpjsonServers"]), declined)
		entry["enabledMcpjsonServers"] = without(stringList(entry["enabledMcpjsonServers"]), declined)
		projects[project] = entry
		return true
	})
}

// IsTrusted reports whether Claude Code's config marks exactly dir, as Claude
// Code resolves it, trusted.
func IsTrusted(configPath, dir string) (bool, error) {
	document, _, err := read(configPath)
	if err != nil {
		return false, err
	}
	return trustedEntry(document, resolved(dir)), nil
}

// IsTrustedOrInherited reports whether dir or one of its ancestors is
// trusted, which is what suppresses Claude Code's trust dialog. It only
// reads; AGM never grants trust outside its own sandboxes.
func IsTrustedOrInherited(configPath, dir string) (bool, error) {
	document, _, err := read(configPath)
	if err != nil {
		return false, err
	}
	for current := resolved(dir); ; current = filepath.Dir(current) {
		if trustedEntry(document, current) {
			return true, nil
		}
		if filepath.Dir(current) == current {
			return false, nil
		}
	}
}

func trustedEntry(document map[string]any, dir string) bool {
	projects, _ := document["projects"].(map[string]any)
	entry, _ := projects[dir].(map[string]any)
	trusted, _ := entry["hasTrustDialogAccepted"].(bool)
	return trusted
}

// ForgetSandbox removes every Claude Code project entry at or below
// sandboxDir, which must itself be an AGM sandbox root. It is called after the
// sandbox is reaped, so a later sandbox reusing the name starts untrusted. The
// sandbox is already gone by then, so its resolved name is rebuilt from the
// parent directory that still exists.
func ForgetSandbox(configPath, sandboxDir string) error {
	if err := requireSandboxDir(sandboxDir); err != nil {
		return err
	}
	if _, statErr := os.Stat(configPath); errors.Is(statErr, os.ErrNotExist) {
		return nil
	}
	resolvedDir := filepath.Join(resolved(filepath.Dir(sandboxDir)), filepath.Base(sandboxDir))
	return update(configPath, func(projects map[string]any) bool {
		changed := false
		for key := range projects {
			if within(key, sandboxDir) || within(key, resolvedDir) {
				delete(projects, key)
				changed = true
			}
		}
		return changed
	})
}

type fileStamp struct {
	exists  bool
	size    int64
	modTime time.Time
	mode    os.FileMode
}

func (s fileStamp) same(other fileStamp) bool {
	return s.exists == other.exists && s.size == other.size && s.modTime.Equal(other.modTime)
}

func stamp(path string) (fileStamp, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return fileStamp{mode: 0o600}, nil
	}
	if err != nil {
		return fileStamp{}, err
	}
	if !info.Mode().IsRegular() {
		return fileStamp{}, fmt.Errorf("claude code config %q is not a regular file", path)
	}
	return fileStamp{exists: true, size: info.Size(), modTime: info.ModTime(), mode: info.Mode().Perm()}, nil
}

func read(path string) (map[string]any, fileStamp, error) {
	before, err := stamp(path)
	if err != nil {
		return nil, fileStamp{}, err
	}
	if !before.exists {
		return map[string]any{}, before, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fileStamp{}, fmt.Errorf("read Claude Code config: %w", err)
	}
	// UseNumber keeps Claude Code's integers (timestamps, counters) exact.
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var document map[string]any
	if err := decoder.Decode(&document); err != nil {
		return nil, fileStamp{}, fmt.Errorf("claude code config %q is not valid JSON: %w", path, err)
	}
	// Decode stops after the first value; rewriting the file would drop
	// whatever follows it.
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, fileStamp{}, fmt.Errorf("claude code config %q has data after its JSON object", path)
	}
	if document == nil {
		document = map[string]any{}
	}
	return document, before, nil
}

// update applies change to the "projects" map under an advisory lock shared
// by AGM processes. Claude Code does not take that lock, so the write is also
// optimistic: if the file changed between read and rename, AGM re-reads and
// re-applies instead of overwriting Claude Code's newer state.
func update(path string, change func(map[string]any) bool) error {
	unlock, err := lock(path)
	if err != nil {
		return err
	}
	defer unlock()
	for range maxWriteAttempts {
		document, before, err := read(path)
		if err != nil {
			return err
		}
		projects, ok := document["projects"].(map[string]any)
		if !ok {
			if document["projects"] != nil {
				return fmt.Errorf("claude code config %q has a non-object \"projects\" field", path)
			}
			projects = map[string]any{}
		}
		if !change(projects) {
			return nil
		}
		document["projects"] = projects
		var encoded bytes.Buffer
		encoder := json.NewEncoder(&encoded)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(document); err != nil {
			return fmt.Errorf("encode Claude Code config: %w", err)
		}
		written, err := replaceIfUnchanged(path, before, encoded.Bytes())
		if err != nil {
			return err
		}
		if written {
			return nil
		}
	}
	return fmt.Errorf("claude code config %q kept changing; trust not recorded", path)
}

func replaceIfUnchanged(path string, before fileStamp, data []byte) (bool, error) {
	temp, err := os.CreateTemp(filepath.Dir(path), ".claude.json.agm-*")
	if err != nil {
		return false, fmt.Errorf("stage Claude Code config: %w", err)
	}
	tempPath := temp.Name()
	defer func() { _ = os.Remove(tempPath) }()
	if err := temp.Chmod(before.mode); err != nil {
		_ = temp.Close()
		return false, err
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return false, err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return false, err
	}
	if err := temp.Close(); err != nil {
		return false, err
	}
	now, err := stamp(path)
	if err != nil {
		return false, err
	}
	if !now.same(before) {
		return false, nil
	}
	if err := os.Rename(tempPath, path); err != nil {
		return false, fmt.Errorf("install Claude Code config: %w", err)
	}
	return true, nil
}

func lock(path string) (func(), error) {
	lockPath := path + ".agm-lock"
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open Claude Code config lock: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("lock Claude Code config: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
	}, nil
}

func stringList(value any) []string {
	items, _ := value.([]any)
	out := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

func union(a, b []string) []any {
	seen := map[string]bool{}
	out := []any{}
	for _, list := range [][]string{a, b} {
		for _, item := range list {
			if !seen[item] {
				seen[item] = true
				out = append(out, item)
			}
		}
	}
	return out
}

func without(items, remove []string) []any {
	drop := map[string]bool{}
	for _, item := range remove {
		drop[item] = true
	}
	out := []any{}
	for _, item := range items {
		if !drop[item] {
			out = append(out, item)
		}
	}
	return out
}
