package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testHome = "/home/test"

// The agm log directory was the single largest unbounded log writer on the
// host: ~/.agm/logs held 197 MB across 36 files with no rotation at all
// (cleanup.jsonl 71 MB, procwatch-metrics.jsonl 51 MB, procwatch.log 22 MB,
// audit.jsonl 18 MB, procwatch-alerts.jsonl 14 MB, gc.jsonl 13 MB). None of
// its appenders call into internal/logrotate, and defaultTargets did not name
// the directory, so log-rotate could never have touched it even when run.
func TestDefaultTargetsCoverAgmLogs(t *testing.T) {
	got := defaultTargets(testHome)
	joined := strings.Join(got, "\n")

	for _, want := range []string{
		filepath.Join(".agm", "logs", "*.jsonl"),
		filepath.Join(".agm", "logs", "*.log"),
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("defaultTargets missing %q\ngot:\n%s", want, joined)
		}
	}
}

// gc.jsonl is what the reclaim health check reads to decide whether the
// collector reclaimed anything. Rotating it must not be the reason that
// history disappears, so it has to be covered by the same glob rather than
// left as a special case someone forgets.
func TestDefaultTargetsCoverGCLog(t *testing.T) {
	joined := strings.Join(defaultTargets(testHome), "\n")
	if !strings.Contains(joined, filepath.Join(".agm", "logs", "*.jsonl")) {
		t.Error("gc.jsonl is not covered by any default target glob")
	}
}

func TestDefaultTargetsKeepExistingTrail(t *testing.T) {
	joined := strings.Join(defaultTargets(testHome), "\n")
	if !strings.Contains(joined, filepath.Join(".agm", "vroom", "trail.jsonl")) {
		t.Error("regression: the vroom decision trail is no longer a default target")
	}
}

// writeBig creates path (and its parents) holding n bytes.
func writeBig(t *testing.T, path string, n int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), n), 0o644); err != nil {
		t.Fatal(err)
	}
}

func sizeOf(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Size()
}

// LRC-10: diskledger.jsonl sits in ~/.agm/logs and so matches *.jsonl, but it
// is the run ledger, not history. Compressed rotation truncates it and the
// ledger reader never opens .gz siblings, so every open run would vanish and
// its bytes could never be attributed as a leak.
func TestRun_DefaultSweepNeverRotatesRunLedger(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ledger := filepath.Join(home, ".agm", "logs", "diskledger.jsonl")
	cleanup := filepath.Join(home, ".agm", "logs", "cleanup.jsonl")
	writeBig(t, ledger, 4096)
	writeBig(t, cleanup, 4096)

	var out, errOut bytes.Buffer
	code, err := run([]string{"--max-size", "1KB"}, &out, &errOut)
	if err != nil || code != 0 {
		t.Fatalf("run = %d, %v (stderr=%s)", code, err, errOut.String())
	}
	if got := sizeOf(t, ledger); got != 4096 {
		t.Errorf("run ledger was rotated by the default sweep: size %d, want 4096", got)
	}
	if got := sizeOf(t, cleanup); got != 0 {
		t.Errorf("ordinary agm log not rotated: size %d, want 0", got)
	}
}

// LRC-10: the exclusion belongs to the unattended sweep only. An operator who
// names the ledger has chosen to rotate it.
func TestRun_ExplicitTargetStillRotatesRunLedger(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ledger := filepath.Join(home, ".agm", "logs", "diskledger.jsonl")
	writeBig(t, ledger, 4096)

	var out, errOut bytes.Buffer
	code, err := run([]string{"--max-size", "1KB", ledger}, &out, &errOut)
	if err != nil || code != 0 {
		t.Fatalf("run = %d, %v (stderr=%s)", code, err, errOut.String())
	}
	if got := sizeOf(t, ledger); got != 0 {
		t.Errorf("explicitly named ledger not rotated: size %d, want 0", got)
	}
}

// LRC-09: rotation compresses then truncates the path, and both follow a
// symlink, so a matching link would let the sweep empty an unrelated file.
func TestRun_SkipsSymlinkTargets(t *testing.T) {
	logs := t.TempDir()
	elsewhere := filepath.Join(t.TempDir(), "precious.db")
	writeBig(t, elsewhere, 4096)
	if err := os.Symlink(elsewhere, filepath.Join(logs, "link.jsonl")); err != nil {
		t.Skipf("symlinks unsupported here: %v", err)
	}

	var out, errOut bytes.Buffer
	code, err := run([]string{"--max-size", "1KB", "--targets", filepath.Join(logs, "*.jsonl")}, &out, &errOut)
	if err != nil || code != 0 {
		t.Fatalf("run = %d, %v (stderr=%s)", code, err, errOut.String())
	}
	if got := sizeOf(t, elsewhere); got != 4096 {
		t.Errorf("symlink target was truncated through the link: size %d, want 4096", got)
	}
	if gz, _ := filepath.Glob(filepath.Join(logs, "*.gz")); len(gz) != 0 {
		t.Errorf("rotated a symlink: %v", gz)
	}
}

// LRC-11: with no resolvable home, every default pattern would become relative
// to the working directory. That is a usage failure, not an empty sweep.
func TestRun_DefaultSweepWithoutHomeIsUsageError(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	stray := filepath.Join(cwd, ".agm", "logs", "cleanup.jsonl")
	writeBig(t, stray, 4096)
	t.Setenv("HOME", "")

	var out, errOut bytes.Buffer
	code, err := run([]string{"--max-size", "1KB"}, &out, &errOut)
	if code != 2 || err == nil {
		t.Fatalf("run = %d, %v; want exit 2 with an error", code, err)
	}
	if got := sizeOf(t, stray); got != 4096 {
		t.Errorf("rotated a cwd-relative log with no home: size %d, want 4096", got)
	}
}

// LRC-01: globs are not recursive, so appenders one level under ~/.agm/logs
// (the agm daemon, the astrocyte incident logs) must be named or they grow
// without bound.
func TestRun_DefaultSweepCoversNestedAgmLogs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	daemon := filepath.Join(home, ".agm", "logs", "daemon", "daemon.log")
	incidents := filepath.Join(home, ".agm", "logs", "astrocyte", "incidents.jsonl")
	writeBig(t, daemon, 4096)
	writeBig(t, incidents, 4096)

	var out, errOut bytes.Buffer
	code, err := run([]string{"--max-size", "1KB"}, &out, &errOut)
	if err != nil || code != 0 {
		t.Fatalf("run = %d, %v (stderr=%s)", code, err, errOut.String())
	}
	for _, p := range []string{daemon, incidents} {
		if got := sizeOf(t, p); got != 0 {
			t.Errorf("%s not rotated: size %d, want 0", p, got)
		}
	}
}
