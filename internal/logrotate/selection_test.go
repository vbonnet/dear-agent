package logrotate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSelectedRetentionRequiresALiveName(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "one.log.20000101-000000.gz")
	if err := os.WriteFile(old, []byte("history"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "one.log.20000101-000001.gz")
	if err := os.Symlink(old, link); err != nil {
		t.Fatal(err)
	}
	r := New(Config{})
	for _, names := range [][]string{nil, {}, {"other.log"}} {
		if err := r.PruneSelected(dir, names); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(old); err != nil || string(got) != "history" {
			t.Fatalf("history changed for %v: %q %v", names, got, err)
		}
	}
	if err := r.PruneSelected(dir, []string{"one.log"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(old); !os.IsNotExist(err) {
		t.Errorf("selected history remains: %v", err)
	}
	if _, err := os.Readlink(link); err != nil {
		t.Errorf("linked entry changed: %v", err)
	}
}
