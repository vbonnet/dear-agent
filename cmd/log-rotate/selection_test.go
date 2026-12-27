package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

const testLogContent = "content that must survive"

func putLog(t *testing.T, name string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(name), 0o700))
	require.NoError(t, os.WriteFile(name, []byte(testLogContent), 0o600))
}

func wantLog(t *testing.T, name, want string) {
	t.Helper()
	got, err := os.ReadFile(name)
	if err != nil || string(got) != want {
		t.Errorf("%s: got %q, %v; want %q", name, got, err, want)
	}
}

func linkLogFixture(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		const privilegeNotHeld = syscall.Errno(1314) // ERROR_PRIVILEGE_NOT_HELD
		if runtime.GOOS == "windows" && errors.Is(err, privilegeNotHeld) {
			t.Skipf("host requires privilege to create a symlink: %v", err)
		}
		t.Fatal(err)
	}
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
	linkLogFixture(t, ledger, filepath.Join(filepath.Dir(live), "redirect.log"))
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
	require.NoError(t, os.MkdirAll(state, 0o700))
	linkLogFixture(t, foreign, filepath.Join(state, "dear-agent"))
	trail := filepath.Join(home, ".agm", "vroom", "trail.jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(trail), 0o700))
	victim := filepath.Join(foreign, "ledger.jsonl")
	putLog(t, victim)
	linkLogFixture(t, victim, trail)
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
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("old selected history was not pruned: %v", err)
	}
	wantLog(t, unrelated, testLogContent)
}

func TestHomeGlobPreservesPatternSyntax(t *testing.T) {
	for _, pattern := range []string{"~/[broken/../chosen.log", "~/[broken", "~/foo*[bad", "~/*/[bad", "~/[a/b]"} {
		t.Run(pattern, func(t *testing.T) {
			home := filepath.Join(t.TempDir(), "home[1]")
			setLogHome(t, home)
			log := filepath.Join(home, "chosen.log")
			putLog(t, log)
			code, err := run([]string{"--max-size", "1B", "~/chosen.log", pattern}, io.Discard, io.Discard)
			if code != 2 || !errors.Is(err, filepath.ErrBadPattern) || !strings.Contains(err.Error(), pattern) {
				t.Errorf("invalid pattern %q: exit %d, error %v", pattern, code, err)
			}
			wantLog(t, log, testLogContent)
		})
	}
	for _, pattern := range []string{"~/missing*/../chosen.log", "~/chosen.log/"} {
		t.Run(pattern, func(t *testing.T) {
			home := t.TempDir()
			setLogHome(t, home)
			log := filepath.Join(home, "chosen.log")
			putLog(t, log)
			code, err := run([]string{"--max-size", "1B", pattern}, io.Discard, io.Discard)
			if code != 0 || err != nil {
				t.Errorf("unmatched pattern %q: exit %d, error %v", pattern, code, err)
			}
			wantLog(t, log, testLogContent)
		})
	}
}

func TestHomeWildcardsNeverSelectNeighbors(t *testing.T) {
	for _, name := range []string{"home*", "home?"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			// No literal home exists. Even a malformed profile must never
			// turn its own directory name into a search pattern.
			setLogHome(t, filepath.Join(root, name))
			other := filepath.Join(root, "home1", "selected.log")
			putLog(t, other)
			code, err := run([]string{"--max-size", "1B", "~/*.log"}, io.Discard, io.Discard)
			if code != 0 || err != nil {
				t.Fatalf("exit %d: %v", code, err)
			}
			wantLog(t, other, testLogContent)
		})
	}
}

func TestHomeGlobUsesNativeSeparator(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	setLogHome(t, filepath.Join(root, "home"))
	selected := filepath.Join(root, "home", "selected.log")
	other := filepath.Join(root, "~", "selected.log")
	putLog(t, selected)
	putLog(t, other)
	code, err := run([]string{"--max-size", "1B", filepath.Join("~", "*.log")}, io.Discard, io.Discard)
	if code != 0 || err != nil {
		t.Fatalf("exit %d: %v", code, err)
	}
	wantLog(t, selected, "")
	wantLog(t, other, testLogContent)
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
	require.NoError(t, os.Link(ledger, filepath.Join(state, "also.log")))
	if code, err := run([]string{"--max-size", "1B"}, io.Discard, io.Discard); err != nil || code != 0 {
		t.Fatalf("exit %d: %v", code, err)
	}
	wantLog(t, name, "")
	wantLog(t, ledger, testLogContent)
}

func TestExplicitSymlinkCannotRotateItsReferent(t *testing.T) {
	home := t.TempDir()
	setLogHome(t, home)
	victim := filepath.Join(home, "state.jsonl")
	alias := filepath.Join(home, "linked.log")
	putLog(t, victim)
	linkLogFixture(t, victim, alias)
	var out bytes.Buffer
	if code, err := run([]string{"--max-size", "1B", alias}, &out, io.Discard); err != nil || code != 0 || !bytes.Contains(out.Bytes(), []byte("no matching log files")) {
		t.Fatalf("exit %d: %v %s", code, err, out.String())
	}
	wantLog(t, victim, testLogContent)
	if _, err := os.Readlink(alias); err != nil {
		t.Errorf("link changed: %v", err)
	}
}

func TestDefaultRotationContinuesAfterDiscoveryFailure(t *testing.T) {
	for _, blocked := range []string{".agm", ".agm/vroom", ".local", ".local/state/dear-agent"} {
		t.Run(blocked, func(t *testing.T) {
			home := t.TempDir()
			setLogHome(t, home)
			trail := filepath.Join(home, ".agm", "vroom", "trail.jsonl")
			other := filepath.Join(home, ".agm", "vroom", "other.log")
			state := filepath.Join(home, ".local", "state", "dear-agent", "run.log")
			for _, path := range []string{trail, other, state} {
				putLog(t, path)
			}
			dir := filepath.Join(home, blocked)
			require.NoError(t, os.Chmod(dir, 0))
			defer os.Chmod(dir, 0o700)
			if _, err := os.ReadDir(dir); !errors.Is(err, os.ErrPermission) {
				t.Skipf("need an inaccessible directory, got %v", err)
			}
			var stderr bytes.Buffer
			code, err := run([]string{"--max-size", "1B"}, io.Discard, &stderr)
			require.NoError(t, os.Chmod(dir, 0o700))
			if code != 1 || err != nil || !bytes.Contains(stderr.Bytes(), []byte(dir)) {
				t.Errorf("want runtime failure for %s, got %d, %v, %s", dir, code, err, stderr.String())
			}
			wantLog(t, other, testLogContent)
			if blocked == ".agm" || blocked == ".agm/vroom" {
				wantLog(t, trail, testLogContent)
				wantLog(t, state, "")
			} else {
				wantLog(t, trail, "")
				wantLog(t, state, testLogContent)
			}
		})
	}
}

func TestDiscoveryFailureWithoutMatches(t *testing.T) {
	home := t.TempDir()
	setLogHome(t, home)
	state := filepath.Join(home, ".local", "state", "dear-agent")
	log := filepath.Join(state, "run.log")
	putLog(t, log)
	require.NoError(t, os.Chmod(state, 0))
	defer os.Chmod(state, 0o700)
	if _, err := os.ReadDir(state); !errors.Is(err, os.ErrPermission) {
		t.Skipf("need an unreadable state directory, got %v", err)
	}

	checkBlockedDirectory(t, state)
}

// An unreadable directory is a discovery failure even in a preview or
// when the explicit pattern would otherwise appear to have no matches.
func checkBlockedDirectory(t *testing.T, state string) {
	t.Helper()
	pattern := filepath.Join(state, "*.log")
	for _, args := range [][]string{nil, {"--dry-run"}, {pattern}, {"--dry-run", pattern}} {
		var out, stderr bytes.Buffer
		code, err := run(args, &out, &stderr)
		if code != 1 || err != nil || !bytes.Contains(stderr.Bytes(), []byte(state)) {
			t.Errorf("%q: want discovery failure for %s, got %d, %v, %s", args, state, code, err, stderr.String())
		}
		if bytes.Contains(out.Bytes(), []byte("no matching log files")) {
			t.Errorf("%q: failed discovery reported a clean scan: %s", args, out.String())
		}
	}
}

func TestRotationFailurePreservesOnlyFailedHistory(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.log")
	good := filepath.Join(dir, "good.log")
	const suffix = ".20000101-000000.gz"
	for _, path := range []string{bad, good, bad + suffix, good + suffix} {
		putLog(t, path)
	}
	require.NoError(t, os.Chmod(bad, 0))
	defer os.Chmod(bad, 0o600)
	if _, err := os.ReadFile(bad); !errors.Is(err, os.ErrPermission) {
		t.Skipf("need an unreadable log, got %v", err)
	}
	var stderr bytes.Buffer
	code, err := run([]string{"--max-size", "1B", bad, good}, io.Discard, &stderr)
	if code != 1 || err != nil || !bytes.Contains(stderr.Bytes(), []byte(bad)) {
		t.Fatalf("want failed rotation of %s, got %d, %v, %s", bad, code, err, stderr.String())
	}
	wantLog(t, good, "")
	wantLog(t, bad+suffix, testLogContent)
	if _, err := os.Stat(good + suffix); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("successful log kept expired history: %v", err)
	}
}

func TestExplicitDiscoveryReportsInaccessibleMatches(t *testing.T) {
	for _, tc := range []struct {
		name, pattern             string
		noRead, neighbor, invalid bool
	}{
		{name: "literal", pattern: "blocked/bad.log"},
		{name: "glob", pattern: "blocked/*.log"},
		{name: "unreadable directory", pattern: "blocked/*.log", noRead: true},
		{name: "healthy neighbor", pattern: "blocked/*.log", neighbor: true},
		{name: "nested glob", pattern: "b*/*.log"},
		{name: "invalid pattern last", pattern: "blocked/*.log", neighbor: true, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			blocked := filepath.Join(dir, "blocked")
			bad, good := filepath.Join(blocked, "bad.log"), filepath.Join(dir, "good.log")
			history := bad + ".20000101-000000.gz"
			for _, path := range []string{bad, good, history} {
				putLog(t, path)
			}
			mode, wantPath := os.FileMode(0o400), bad // List names but deny access to metadata.
			if tc.noRead {
				mode, wantPath = 0, blocked
			}
			require.NoError(t, os.Chmod(blocked, mode))
			defer os.Chmod(blocked, 0o700)
			if _, err := os.Lstat(bad); !errors.Is(err, os.ErrPermission) {
				t.Skipf("need denied lookup, got %v", err)
			}
			args := []string{"--max-size", "1B", filepath.Join(dir, tc.pattern)}
			if tc.neighbor {
				args = append(args, good)
			}
			if tc.invalid {
				args = append(args, "[bad")
			}
			var out, stderr bytes.Buffer
			code, err := run(args, &out, &stderr)
			require.NoError(t, os.Chmod(blocked, 0o700))
			if tc.invalid {
				if code != 2 || !errors.Is(err, filepath.ErrBadPattern) {
					t.Errorf("bad input must win over discovery errors: exit %d, %v", code, err)
				}
			} else if code != 1 || err != nil || !strings.Contains(stderr.String(), wantPath) || strings.Contains(out.String(), "no matching") {
				t.Errorf("exit %d, error %v, stdout %q, stderr %q", code, err, out.String(), stderr.String())
			}
			wantLog(t, bad, testLogContent)
			wantLog(t, history, testLogContent)
			if tc.neighbor && !tc.invalid {
				wantLog(t, good, "")
			} else {
				wantLog(t, good, testLogContent)
			}
		})
	}
}

func TestNestedGlobIgnoresRegularSiblings(t *testing.T) {
	dir := t.TempDir()
	other, selected := filepath.Join(dir, "a.log"), filepath.Join(dir, "b", "b.log")
	putLog(t, other)
	putLog(t, selected)
	args := []string{"--max-size", "1B", filepath.Join(dir, "*", "*.log"), filepath.Join(other, "*.log")}
	if code, err := run(args, io.Discard, io.Discard); code != 0 || err != nil {
		t.Fatalf("exit %d: %v", code, err)
	}
	wantLog(t, selected, "")
	wantLog(t, other, testLogContent)
}

func TestExplicitParentAfterDirectoryLink(t *testing.T) {
	root, other := t.TempDir(), t.TempDir()
	nested := filepath.Join(other, "nested")
	require.NoError(t, os.Mkdir(nested, 0o700))
	link := filepath.Join(root, "link")
	linkLogFixture(t, nested, link)
	unrelated, selected := filepath.Join(root, "a.log"), filepath.Join(other, "a.log")
	putLog(t, unrelated)
	putLog(t, selected)
	path := link + filepath.FromSlash("/../a.log")
	if info, err := os.Lstat(path); err != nil {
		t.Fatal(err)
	} else if target, err := os.Stat(selected); err != nil || !os.SameFile(info, target) {
		t.Skip("host resolves parent segments before traversing directory links")
	}
	if code, err := run([]string{"--max-size", "1B", path}, io.Discard, io.Discard); code != 0 || err != nil {
		t.Fatalf("exit %d: %v", code, err)
	}
	wantLog(t, selected, "")
	wantLog(t, unrelated, testLogContent)
}

func TestExplicitHomePatternRejectsRelativeHome(t *testing.T) {
	t.Chdir(t.TempDir())
	setLogHome(t, "relative")
	live := filepath.Join("relative", "run.log")
	putLog(t, live)
	if code, err := run([]string{"--max-size", "1B", "~/*.log"}, io.Discard, io.Discard); code != 2 || err == nil {
		t.Fatalf("invalid home: exit %d, err %v", code, err)
	}
	wantLog(t, live, testLogContent)
}
