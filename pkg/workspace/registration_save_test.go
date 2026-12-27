package workspace

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestSaveConfigPublishesCompletePrivateSnapshot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cfg := &Config{Version: 1, Workspaces: []Workspace{{Name: "example", Root: dir, Enabled: true}}}
	if err := os.WriteFile(path, []byte("old snapshot\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	if err := SaveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	old, err := io.ReadAll(reader)
	if err != nil || string(old) != "old snapshot\n" {
		t.Fatalf("open reader lost prior snapshot: %q (%v)", old, err)
	}
	published, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(published.Workspaces) != 1 || published.Workspaces[0].Name != "example" {
		t.Fatalf("unexpected saved registry: %+v", published)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("registry mode = %o, want 0600", info.Mode().Perm())
	}
}

func TestSaveConfigPreservesSymlinkAndBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	target := filepath.Join(dir, "managed.yaml")
	cfg := &Config{Version: 1, Workspaces: []Workspace{{Name: "example", Root: dir, Enabled: true}}}
	if err := os.WriteFile(target, []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("managed.yaml", path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".backup", []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := SaveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	if link, err := os.Readlink(path); err != nil || link != "managed.yaml" {
		t.Fatalf("changed link %q: %v", link, err)
	}
	if _, err := LoadConfig(target); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path + ".backup"); err != nil || string(data) != "keep" {
		t.Fatalf("clobbered backup: %q (%v)", data, err)
	}
}

func TestSaveConfigPreservesPriorStateOnFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cfg := &Config{Version: 1, Workspaces: []Workspace{{Name: "example", Root: dir, Enabled: true}}}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := SaveConfig(path, cfg); err == nil {
		t.Fatal("saved over directory")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || !entries[0].IsDir() || entries[0].Name() != "config.yaml" {
		t.Fatalf("unexpected files after failed rename: %v (%v)", entries, err)
	}
	path = filepath.Join(dir, "existing.yaml")
	if err := os.WriteFile(path, []byte("preserve"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := SaveConfig(path, &Config{}); err == nil {
		t.Fatal("invalid registration accepted")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "preserve" {
		t.Fatalf("lost prior data: %q (%v)", data, err)
	}
}

// A failed save through a broken link must not create an unintended registry.
func TestSaveConfigLeavesDanglingLinkAlone(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.Symlink("absent.yaml", path); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{Version: 1, Workspaces: []Workspace{{Name: "example", Root: dir, Enabled: true}}}
	if err := SaveConfig(path, cfg); err == nil {
		t.Fatal("save through unresolved link succeeded")
	}
	if link, err := os.Readlink(path); err != nil || link != "absent.yaml" {
		t.Fatalf("registry link changed: %q (%v)", link, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "config.yaml" {
		t.Fatalf("unexpected files after failed link resolution: %v (%v)", entries, err)
	}
}
