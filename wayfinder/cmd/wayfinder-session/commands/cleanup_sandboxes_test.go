package commands

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/wayfinder/pkg/sandbox"
)

func TestCleanupSandboxesConfirmationAndRetry(t *testing.T) {
	repo := gittest.NewRepo(t)
	t.Chdir(repo)
	dir := t.TempDir()
	defer SetProjectDirectory(projectDirectory)
	SetProjectDirectory(dir)
	manager := sandbox.NewManager(dir)
	create := func(name string) *sandbox.Sandbox {
		t.Helper()
		sb, err := manager.CreateSandbox(name)
		if err != nil {
			t.Fatal(err)
		}
		if sb.WorktreePath == "" {
			t.Fatal("missing worktree")
		}
		return sb
	}
	// Names are not unique. A locked first entry must not hide its neighbor.
	locked, free := create("same"), create("same")
	if free.ID < locked.ID {
		locked, free = free, locked
	}
	gittest.Run(t, repo, "worktree", "lock", locked.WorktreePath)
	run := func(input string) error {
		cmd := *CleanupSandboxesCmd
		cmd.SetIn(strings.NewReader(input))
		return cmd.RunE(&cmd, nil)
	}
	check := func(sb *sandbox.Sandbox, exists bool) {
		t.Helper()
		for _, path := range []string{sb.WorktreePath, filepath.Join(dir, sb.ID, ".wayfinder-project")} {
			if _, err := os.Stat(path); (exists && err != nil) || (!exists && !os.IsNotExist(err)) {
				t.Fatalf("stat %s = %v, want exists %t", path, err, exists)
			}
		}
	}
	if err := run("\n"); err != nil {
		t.Fatal(err)
	}
	check(free, true)
	if err := run("yes\n"); err == nil {
		t.Error("cleanup reported success with a locked worktree")
	}
	check(free, false)
	check(locked, true)
	gittest.Run(t, repo, "worktree", "unlock", locked.WorktreePath)
	if err := run("y\n"); err != nil {
		t.Fatal(err)
	}
	check(locked, false)
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	SetProjectDirectory(file)
	if err := run("yes\n"); err == nil {
		t.Error("cleanup reported success when the sandbox list was unreadable")
	}
}
