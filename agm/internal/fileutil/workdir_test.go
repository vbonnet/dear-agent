package fileutil

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWorkingDir(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "work")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	// What macOS answers, before and after the folder is deleted.
	stillNamed := func() (string, error) { return dir, nil }

	if got, err := WorkingDir(); err != nil || got != dir {
		t.Fatalf("WorkingDir() = %q, %v; want %q", got, err, dir)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if got, err := WorkingDir(); err == nil {
		t.Errorf("WorkingDir() = %q in a deleted folder, want an error", got)
	}
	if got, err := workingDir(stillNamed); err == nil {
		t.Errorf("workingDir = %q for a deleted folder that is still named, want an error", got)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := workingDir(stillNamed); err == nil {
		t.Errorf("workingDir = %q for another folder of the same name, want an error", got)
	}
}
