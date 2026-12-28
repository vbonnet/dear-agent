package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/pkg/diskledger"
)

func TestOpenRunNeedsPositiveOwnerEvidence(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX command fixture")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")
	path := filepath.Join(home, "ledger.jsonl")
	l, err := diskledger.New(path)
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	if err := l.Open(diskledger.Run{RunID: "r", Owner: "owner-id", Path: scratch, Kind: diskledger.KindScratch}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scratch, "growth"), make([]byte, 1<<20), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, observation    string
		exit, leaks, unknown int
	}{
		{"unavailable", "", 1, 0, 1},
		{"unobserved", `{"sessions":[{"id":"owner-id","status":"unknown"}]}`, 1, 0, 1},
		{"missing", `{"sessions":[{"id":"another-id","status":"stopped"}]}`, 1, 0, 1},
		{"malformed", "{", 1, 0, 1},
		{"active", `{"sessions":[{"id":"owner-id","status":"active"}]}`, 0, 0, 0},
		{"stopped", `{"sessions":[{"id":"owner-id","status":"stopped"}]}`, 1, 1, 0},
		{"archived", `{"sessions":[{"id":"owner-id","status":"archived"}]}`, 1, 1, 0},
		{"ambiguous", `{"sessions":[{"id":"owner-id","status":"stopped"},{"id":"owner-id","status":"active"}]}`, 1, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			t.Setenv("PATH", bin)
			if tc.observation != "" {
				script := "#!/bin/sh\nprintf '%s\\n' '" + tc.observation + "'\n"
				if err := os.WriteFile(filepath.Join(bin, "agm"), []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
			}
			var out, stderr bytes.Buffer
			exit, err := run([]string{"--ledger", path, "--json", "--grace=0"}, &out, &stderr)
			var result struct {
				Leaks         []diskledger.Record `json:"leaks"`
				UnknownGrowth []diskledger.Record `json:"unverified_growth"`
				Unverified    int                 `json:"unverified_owners"`
				LeakedBytes   int64               `json:"leaked_bytes_total"`
			}
			if err != nil || json.Unmarshal(out.Bytes(), &result) != nil || exit != tc.exit || len(result.Leaks) != tc.leaks || result.Unverified != tc.unknown || len(result.UnknownGrowth) != 0 || (result.LeakedBytes > 0) != (tc.leaks > 0) {
				t.Fatalf("owner %s: exit=%d err=%v result=%+v stderr=%s", tc.name, exit, err, result, stderr.String())
			}
		})
	}
}

func TestUnscopedReclaimCannotChangeTheReport(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")
	for _, args := range [][]string{
		{"--bytes-reclaimed=256"},
		{"--reclaim-root=untracked", "--bytes-reclaimed=1"},
		{"--reclaim-root=gomodcache"},
	} {
		var out, stderr bytes.Buffer
		if exit, _ := run(args, &out, &stderr); exit != 3 || out.Len() != 0 {
			t.Errorf("invalid observation %v: exit=%d report length=%d", args, exit, out.Len())
		}
	}
	var out, stderr bytes.Buffer
	if exit, err := run([]string{"--reclaim-root=gomodcache", "--bytes-reclaimed=0"}, &out, &stderr); exit != 0 || err != nil {
		t.Errorf("valid measured zero: exit=%d err=%v stderr=%s", exit, err, stderr.String())
	}
}

func TestInvalidArgumentsLeaveNoReportOrHeartbeat(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")
	for _, arg := range []string{"unexpected", "--grace=-1s", "--window=0s", "--bytes-reclaimed=-2"} {
		heartbeat := filepath.Join(home, "heartbeat")
		var out, stderr bytes.Buffer
		exit, _ := run([]string{"--heartbeat", heartbeat, arg}, &out, &stderr)
		if _, err := os.Lstat(heartbeat); !os.IsNotExist(err) || exit != 3 || strings.TrimSpace(out.String()) != "" {
			t.Errorf("%q: exit=%d, heartbeat stat=%v, report length %d", arg, exit, err, out.Len())
		}
	}
}

// Publishing the heartbeat replaces the file it names. Pointed at the ledger, it
// would leave a verdict where the run history was.
func TestHeartbeatCannotReplaceTheLedger(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CACHE_HOME", "")
	t.Chdir(dir)
	const history = `{"run_id":"r1"}` + "\n"
	if err := os.WriteFile("runs", []byte(history), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{"runs", "./runs"}, {filepath.Join(dir, "runs"), "runs"}, {"absent", "./absent"}} {
		var out, stderr bytes.Buffer
		exit, err := run([]string{"--ledger", pair[0], "--heartbeat", pair[1]}, &out, &stderr)
		if exit != exitUsage || err == nil || out.Len() != 0 {
			t.Errorf("ledger %q, heartbeat %q: exit=%d err=%v report length %d", pair[0], pair[1], exit, err, out.Len())
		}
	}
	if got, err := os.ReadFile("runs"); err != nil || string(got) != history {
		t.Errorf("ledger = %q, %v, want it untouched", got, err)
	}
}

func TestHeartbeatWithDirectorySuffixPreservesFiles(t *testing.T) {
	for _, suffix := range []string{"/", "/."} {
		for _, target := range []string{"runs", "unrelated"} {
			t.Run(target+suffix, func(t *testing.T) {
				dir := t.TempDir()
				t.Setenv("HOME", dir)
				t.Setenv("XDG_CACHE_HOME", "")
				t.Chdir(dir)
				const history = `{"run_id":"existing"}` + "\n"
				if err := os.WriteFile(target, []byte(history), 0o600); err != nil {
					t.Fatal(err)
				}
				var out, stderr bytes.Buffer
				code, err := run([]string{"--ledger", "runs", "--heartbeat", target + suffix}, &out, &stderr)
				if target == "runs" {
					if code != exitUsage || err == nil || out.Len() != 0 {
						t.Errorf("ledger alias accepted: exit=%d error=%v report length=%d", code, err, out.Len())
					}
				} else if code != 0 || err != nil || out.Len() == 0 || stderr.Len() == 0 {
					t.Errorf("invalid heartbeat should warn and preserve the verdict: exit=%d error=%v stderr=%s", code, err, stderr.String())
				}
				if data, readErr := os.ReadFile(target); readErr != nil || string(data) != history {
					t.Errorf("changed existing file %q, read error=%v", target, readErr)
				}
			})
		}
	}
}

func TestHeartbeatCreatesPhysicalParents(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CACHE_HOME", "")
	t.Chdir(root)
	if err := os.MkdirAll("real/child", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real/child", "alias"); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	code, err := run([]string{"--ledger", "runs", "--heartbeat", "alias/../reports/status"}, &out, &stderr)
	if data, readErr := os.ReadFile("real/reports/status"); code != 0 || err != nil || readErr != nil || !json.Valid(data) {
		t.Errorf("physical heartbeat: exit=%d error=%v read=%v stderr=%s", code, err, readErr, stderr.String())
	}
	if _, err := os.Stat("reports"); !os.IsNotExist(err) {
		t.Errorf("created unrelated report directory, stat error=%v", err)
	}
}

func TestHeartbeatThroughSymlinkAndParent(t *testing.T) {
	for _, tc := range []struct {
		name, ledger string
		collision    bool
	}{
		{"physical parent", "real/runs", true},
		{"different directory", "runs", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("HOME", dir)
			t.Setenv("XDG_CACHE_HOME", "")
			child := filepath.Join(dir, "real", "child")
			if err := os.MkdirAll(child, 0o700); err != nil {
				t.Fatal(err)
			}
			link := filepath.Join(dir, "alias")
			if err := os.Symlink(child, link); err != nil {
				t.Fatal(err)
			}
			// filepath.Join would discard the traversal we want the OS to resolve.
			pulse := link + filepath.FromSlash("/../runs")
			ledger := filepath.Join(dir, tc.ledger)
			var out, stderr bytes.Buffer
			code, err := run([]string{"--ledger", ledger, "--heartbeat", pulse}, &out, &stderr)
			if _, statErr := os.Lstat(ledger); !os.IsNotExist(statErr) {
				t.Errorf("heartbeat created the absent ledger, stat error=%v", statErr)
			}
			if tc.collision {
				if code != exitUsage || err == nil || out.Len() != 0 {
					t.Errorf("alias accepted: exit=%d error=%v report length=%d", code, err, out.Len())
				}
				return
			}
			if data, readErr := os.ReadFile(pulse); code != 0 || err != nil || readErr != nil || !json.Valid(data) {
				t.Errorf("distinct heartbeat: exit=%d error=%v read=%v stderr=%s", code, err, readErr, stderr.String())
			}
		})
	}
}

func TestHeartbeatAndLedgerWithMatchingNames(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CACHE_HOME", "")
	ledger := filepath.Join(dir, "ledger", "runs")
	for _, suffix := range []string{"/", "/."} {
		var out, stderr bytes.Buffer
		code, err := run([]string{"--ledger", ledger + suffix, "--heartbeat", ledger}, &out, &stderr)
		if code != exitUsage || err == nil || out.Len() != 0 {
			t.Errorf("suffix %q: exit=%d error=%v report length=%d", suffix, code, err, out.Len())
		}
	}
	pulse := filepath.Join(dir, "report", "runs")
	var out, stderr bytes.Buffer
	code, err := run([]string{"--ledger", ledger, "--heartbeat", pulse}, &out, &stderr)
	if code != 0 || err != nil || out.Len() == 0 {
		t.Fatalf("unrelated paths: exit=%d error=%v stderr=%s", code, err, stderr.String())
	}
	if data, err := os.ReadFile(pulse); err != nil || !json.Valid(data) {
		t.Errorf("missing or invalid heartbeat: %v", err)
	}
	if _, err := os.Stat(ledger); !os.IsNotExist(err) {
		t.Errorf("expected ledger to remain absent, stat error=%v", err)
	}
}

// No history file exists at first startup. A heartbeat must not create one,
// including through another name for a parent directory.
func TestHeartbeatCannotCreateTheLedger(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")
	alias := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(home, alias); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path string
		useDefault bool
	}{
		{"absent", "runs", false},
		{"missing parents", "logs/new/runs", false},
		{"default location", ".agm/logs/diskledger.jsonl", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(home, tc.path)
			args := []string{"--heartbeat", filepath.Join(alias, tc.path)}
			if !tc.useDefault {
				args = append(args, "--ledger", path)
			}
			var out, stderr bytes.Buffer
			code, err := run(args, &out, &stderr)
			if code != exitUsage || err == nil || out.Len() != 0 {
				t.Errorf("exit=%d error=%v report length=%d", code, err, out.Len())
			}
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Errorf("expected no ledger, stat error=%v", err)
			}
		})
	}
}

// On first use, publishing the heartbeat must leave the ledger usable as a file.
func TestFirstRunLedgerAndHeartbeatPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")
	t.Chdir(home)
	if err := os.Symlink(home, "alias"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, ledger, heartbeat string
		conflict                bool
	}{
		{"ledger as parent", "runs", "runs/status", true},
		{"heartbeat as parent", "logs/runs", "logs", true},
		{"aliased parent", "history", "alias/history/reports/status", true},
		{"similar names", "run", "run-state/status", false},
		{"siblings", "state/runs", "state/status", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			code, err := run([]string{"--ledger", tc.ledger, "--heartbeat", tc.heartbeat}, &out, &stderr)
			if tc.conflict {
				if code != 3 || err == nil || out.Len() != 0 {
					t.Errorf("exit=%d error=%v report length=%d", code, err, out.Len())
				}
				for _, path := range []string{tc.ledger, tc.heartbeat} {
					if _, err := os.Lstat(path); !os.IsNotExist(err) {
						t.Errorf("%s should remain absent, stat error=%v", path, err)
					}
				}
				return
			}
			data, readErr := os.ReadFile(tc.heartbeat)
			if code != 0 || err != nil || readErr != nil || !json.Valid(data) {
				t.Errorf("exit=%d error=%v heartbeat=%v stderr=%s", code, err, readErr, stderr.String())
			}
		})
	}
}
