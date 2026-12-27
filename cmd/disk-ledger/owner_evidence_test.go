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
