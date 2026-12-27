package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"
)

const testLogContent = "content that must survive"

func putLog(t *testing.T, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(testLogContent), 0600); err != nil {
		t.Fatal(err)
	}
}

func wantLog(t *testing.T, name, want string) {
	t.Helper()
	got, err := os.ReadFile(name)
	if err != nil || string(got) != want {
		t.Errorf("%s: got %q, %v; want %q", name, got, err, want)
	}
}

func TestDefaultRotationRequiresAbsoluteHome(t *testing.T) {
	for _, home := range []string{"", ".", "relative"} {
		t.Run("home="+home, func(t *testing.T) {
			t.Chdir(t.TempDir())
			setLogHome(t, home)
			name := filepath.Join(home, ".agm", "vroom", "trail.jsonl")
			putLog(t, name)
			code, err := run([]string{"--max-size", "1B"}, io.Discard, io.Discard)
			if err == nil || code != 2 {
				t.Errorf("invalid home %q: exit %d, err %v", home, code, err)
			}
			wantLog(t, name, testLogContent)
		})
	}
}

func TestDefaultRotationUsesLiteralHomeAndRegularFiles(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home[1]")
	setLogHome(t, home)
	log := func(base string) string { return filepath.Join(base, ".local", "state", "dear-agent", "run.log") }
	live, other := log(home), log(filepath.Join(root, "home1"))
	putLog(t, live)
	putLog(t, other)
	ledger := filepath.Join(home, ".agm", "logs", "diskledger.jsonl")
	putLog(t, ledger)
	if err := os.Symlink(ledger, filepath.Join(filepath.Dir(live), "redirect.log")); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code, err := run([]string{"--max-size", "1B"}, &out, io.Discard); code != 0 || err != nil {
		t.Fatalf("exit %d: %v", code, err)
	}
	wantLog(t, live, "")
	wantLog(t, other, testLogContent)
	wantLog(t, ledger, testLogContent)
}

func TestDefaultRotationLeavesRedirectedTargetsAlone(t *testing.T) {
	home := t.TempDir()
	setLogHome(t, home)
	foreign := t.TempDir()
	unrelated := filepath.Join(foreign, "external.log")
	putLog(t, unrelated)
	state := filepath.Join(home, ".local", "state")
	if err := os.MkdirAll(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(foreign, filepath.Join(state, "dear-agent")); err != nil {
		t.Fatal(err)
	}
	trail := filepath.Join(home, ".agm", "vroom", "trail.jsonl")
	if err := os.MkdirAll(filepath.Dir(trail), 0700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(foreign, "ledger.jsonl")
	putLog(t, victim)
	if err := os.Symlink(victim, trail); err != nil {
		t.Fatal(err)
	}
	if code, err := run([]string{"--max-size", "1B"}, io.Discard, io.Discard); code != 0 || err != nil {
		t.Fatalf("exit %d: %v", code, err)
	}
	wantLog(t, unrelated, testLogContent)
	wantLog(t, victim, testLogContent)
}

func TestRotationPrunesOnlySelectedHistory(t *testing.T) {
	root := t.TempDir()
	selected := filepath.Join(root, "chosen.log")
	old := selected + ".20000101-000000.gz"
	unrelated := filepath.Join(root, "diskledger.jsonl.20000101-000000.gz")
	for _, p := range []string{selected, old, unrelated} {
		putLog(t, p)
	}
	if code, err := run([]string{selected}, io.Discard, io.Discard); code != 0 || err != nil {
		t.Fatalf("exit %d: %v", code, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("old selected history was not pruned: %v", err)
	}
	wantLog(t, unrelated, testLogContent)
}
func TestHomeGlobUsesOnlyTheRequestedDirectory(t *testing.T) {
	root := t.TempDir()
	setLogHome(t, filepath.Join(root, "home[1]"))
	selected := filepath.Join(root, "home[1]", "selected.log")
	other := filepath.Join(root, "home1", "selected.log")
	putLog(t, selected)
	putLog(t, other)
	if code, err := run([]string{"--max-size", "1B", "--targets", "~/*.log"}, io.Discard, io.Discard); err != nil || code != 0 {
		t.Fatalf("exit %d: %v", code, err)
	}
	wantLog(t, selected, "")
	wantLog(t, other, testLogContent)
}

func TestDefaultRotationPreservesSharedInodes(t *testing.T) {
	home := t.TempDir()
	setLogHome(t, home)
	state := filepath.Join(home, ".local", "state", "dear-agent")
	name := filepath.Join(state, "real.log")
	putLog(t, name)
	ledger := filepath.Join(home, "diskledger.jsonl")
	putLog(t, ledger)
	if err := os.Link(ledger, filepath.Join(state, "also.log")); err != nil {
		t.Fatal(err)
	}
	if code, err := run([]string{"--max-size", "1B"}, io.Discard, io.Discard); err != nil || code != 0 {
		t.Fatalf("exit %d: %v", code, err)
	}
	wantLog(t, name, "")
	wantLog(t, ledger, testLogContent)
}

func setLogHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	// Stop before any default sweep if this platform uses a different home source.
	actual, err := os.UserHomeDir()
	if home == "" && err != nil {
		return
	}
	if err != nil || actual != home {
		t.Fatalf("test home was not selected: %q, %v", actual, err)
	}
}

func TestExplicitSymlinkCannotRotateItsReferent(t *testing.T) {
	home := t.TempDir()
	setLogHome(t, home)
	victim := filepath.Join(home, "state.jsonl")
	alias := filepath.Join(home, "linked.log")
	putLog(t, victim)
	if err := os.Symlink(victim, alias); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code, err := run([]string{"--max-size", "1B", alias}, &out, io.Discard); err != nil || code != 0 || !bytes.Contains(out.Bytes(), []byte("no matching log files")) {
		t.Fatalf("exit %d: %v %s", code, err, out.String())
	}
	wantLog(t, victim, testLogContent)
	if _, err := os.Readlink(alias); err != nil {
		t.Errorf("link changed: %v", err)
	}
}
