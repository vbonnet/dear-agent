//go:build darwin || linux

package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type trimReceipt struct {
	Removed int64 `json:"bytes_reclaimed"`
	Volumes map[string]struct {
		Before *int64 `json:"available_before_bytes"`
		After  *int64 `json:"available_after_bytes"`
		Delta  *int64 `json:"delta_bytes"`
		Error  string `json:"error"`
	} `json:"volume_space"`
}

func readTrimReceipt(t *testing.T, res canonicalCacheTrimResult) trimReceipt {
	t.Helper()
	data, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var got trimReceipt
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestCanonicalCacheReportsVolumeMovementSeparately(t *testing.T) {
	parent := t.TempDir()
	root := mkBuildCache(t, filepath.Join(parent, "go-build"))
	// The same inode survives under another name after the cache is emptied.
	source := filepath.Join(root, "00", shardEntryName("00"))
	survivor := filepath.Join(parent, "survivor")
	if err := os.Link(source, survivor); err != nil {
		t.Fatal(err)
	}
	ageTrimEntries(t, root)
	before := cacheBytes(t, root)
	cfg := canonicalCacheConfig{Dirs: []string{root}, MaxBytes: 1}
	for _, c := range []canonicalCacheConfig{cfg, {Dirs: cfg.Dirs, MaxBytes: before, Trim: true}} {
		preview := readTrimReceipt(t, trimCanonicalCaches(c))
		if preview.Removed != 0 || len(preview.Volumes) != 0 {
			t.Fatalf("unexecuted trim reported measurements: %+v", preview)
		}
	}
	cfg.Trim = true
	result := trimCanonicalCaches(cfg)
	if len(result.Errors) != 0 || nonEmptyShards(t, root) != 0 {
		t.Fatalf("unsuccessful trim: %+v", result)
	}
	if data, err := os.ReadFile(survivor); err != nil || string(data) != "0123456789" {
		t.Fatalf("other name changed: %q %v", data, err)
	}
	report := readTrimReceipt(t, result)
	obs, ok := report.Volumes[root]
	if !ok || len(report.Volumes) != 1 || obs.Before == nil || obs.After == nil || obs.Delta == nil || obs.Error != "" {
		t.Fatalf("missing volume samples for a successful trim: %+v", report)
	}
	if *obs.Before < 0 || *obs.After < 0 || *obs.After-*obs.Before != *obs.Delta || report.Removed != before {
		t.Errorf("incorrect receipt: %+v", report)
	}
	summary := summarizeCanonicalCacheTrim(result)
	if !strings.Contains(summary, "logical") || !strings.Contains(summary, "volume") || strings.Contains(summary, " reclaimed") {
		t.Errorf("ambiguous report: %s", summary)
	}
}

func TestCacheFailedTrimCannotReportSuccessfulReclaim(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	root := mkBuildCache(t, filepath.Join(t.TempDir(), "go-build"))
	ageTrimEntries(t, root)
	shard := filepath.Join(root, "00")
	if err := os.Chmod(shard, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(shard, 0o700) })
	other := mkBuildCache(t, filepath.Join(t.TempDir(), "go-build"))
	ageTrimEntries(t, other)
	skipped := t.TempDir()
	res := trimCanonicalCaches(canonicalCacheConfig{Dirs: []string{root, other, skipped}, MaxBytes: 1, Trim: true})
	if res.Errors[shard] == "" || nonEmptyShards(t, root) != 1 || len(res.Trimmed) != 2 {
		t.Fatalf("partial trim lost evidence: %+v", res)
	}
	report := readTrimReceipt(t, res)
	if _, found := report.Volumes[skipped]; found || res.Skipped[skipped] == "" || len(report.Volumes) != 2 {
		t.Fatalf("skipped root received an observation: %+v", res)
	}
	if sample := report.Volumes[other]; sample.Delta == nil || sample.Error != "" || nonEmptyShards(t, other) != 0 {
		t.Fatalf("failure in the first root affected the second: %+v", sample)
	}
	obs, ok := report.Volumes[root]
	if !ok || obs.Error == "" || obs.Delta != nil {
		t.Fatalf("failed trim should have no measured result: %+v", obs)
	}
	if !strings.Contains(summarizeCanonicalCacheTrim(res), obs.Error) {
		t.Errorf("missing cause of unavailable measurement: %s", summarizeCanonicalCacheTrim(res))
	}
}

// The cache can remain traversable for a trim after losing permission to
// open its root for sampling. Only the volume observation should fail.
func TestUnreadableVolumeDoesNotCancelTrim(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	root := mkBuildCache(t, filepath.Join(t.TempDir(), "go-build"))
	ageTrimEntries(t, root)
	cfg := canonicalCacheConfig{Dirs: []string{root}, MaxBytes: 1, Trim: true}.withDefaults()
	m, ok := measureRemovable(root, cfg)
	if !ok || m.total == 0 || len(m.errs) > 0 {
		t.Fatal("could not measure populated cache")
	}
	if err := os.Chmod(root, 0o100); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	if f, err := os.Open(root); err == nil {
		f.Close()
		t.Skip("platform permits opening a search-only directory")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	res := canonicalCacheTrimResult{Errors: make(map[string]string)}
	res.VolumeSpace = map[string]volumeReceipt{root: trimWithVolumeReceipt(m, cfg, &res)}
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	got := readTrimReceipt(t, res)
	sample := got.Volumes[root]
	if len(res.Errors) != 0 || nonEmptyShards(t, root) != 0 || got.Removed != m.total {
		t.Fatalf("missing volume reading changed the trim: %+v", res)
	}
	if sample.Error == "" || sample.Delta != nil || sample.Before != nil || sample.After != nil {
		t.Fatalf("unexpected measurement for unreadable cache: %+v", sample)
	}
}

func TestFailedGrowingShardCannotSubtractFromOtherRemovals(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	root := mkBuildCache(t, filepath.Join(t.TempDir(), "go-build"))
	ageTrimEntries(t, root)
	cfg := canonicalCacheConfig{Dirs: []string{root}, MaxBytes: 1, Trim: true}.withDefaults()
	shard := filepath.Join(root, "00")
	initial := cacheBytes(t, root)
	bad := filepath.Join(shard, shardEntryName("00"))
	prior, err := os.Stat(bad)
	if err != nil {
		t.Fatal(err)
	}
	m, ok := measureRemovable(root, cfg)
	if !ok || len(m.errs) != 0 || m.total != initial {
		t.Fatal("could not measure populated cache")
	}
	if err := os.WriteFile(bad, make([]byte, 8192), 0o600); err != nil {
		t.Fatal(err)
	}
	aged(t, bad, 48*time.Hour)
	if err := os.Chmod(shard, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(shard, 0o700) })
	res := canonicalCacheTrimResult{Errors: make(map[string]string)}
	sample := trimWithVolumeReceipt(m, cfg, &res)
	if sample.Error == "" || res.Errors[shard] == "" || nonEmptyShards(t, root) != 1 {
		t.Fatalf("expected one failed shard: %+v, %+v", sample, res)
	}
	if want := initial - prior.Size(); res.BytesReclaimed != want {
		t.Errorf("failed growth changed logical removals: got %d, want %d", res.BytesReclaimed, want)
	}
}

func TestUnavailableMeasurementHasReasonAndNoCounters(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = availableBytes(dir)
	if err == nil {
		t.Fatal("closed handle reported usable counters")
	}
	// A failed attempt may have a volume observation but no successful removal.
	res := canonicalCacheTrimResult{Scanned: 1, VolumeSpace: map[string]volumeReceipt{"cache": unavailableVolume(err)}}
	obs := readTrimReceipt(t, res).Volumes["cache"]
	if obs.Error == "" || obs.Before != nil || obs.After != nil || obs.Delta != nil {
		t.Errorf("invalid measurement was published: %+v", obs)
	}
	summary := summarizeCanonicalCacheTrim(res)
	if !strings.Contains(summary, obs.Error) || !strings.Contains(summary, `"cache"`) || !strings.Contains(summary, "1 trim attempt") {
		t.Errorf("failed attempt missing from summary: %s", summary)
	}
}

func TestVolumeSummarySeparatesMixedAttempts(t *testing.T) {
	res := canonicalCacheTrimResult{
		Scanned:        2,
		Trimmed:        []string{"z-cache"},
		BytesReclaimed: 10,
		VolumeSpace: map[string]volumeReceipt{
			"z-cache": observedMovement(90, 86),
			"a-cache": {Error: "incomplete trim"},
		},
	}
	got := readTrimReceipt(t, res)
	delta := got.Volumes["z-cache"].Delta
	if got.Removed != 10 || delta == nil || *delta != -4 || got.Volumes["a-cache"].Delta != nil || got.Volumes["a-cache"].Error == "" {
		t.Fatalf("mixed trim receipt: %+v", got)
	}
	summary := summarizeCanonicalCacheTrim(res)
	for _, want := range []string{"2 trim attempts", "10 B estimated logical", "a-cache", "incomplete trim", "z-cache", "-4 B"} {
		if !strings.Contains(summary, want) {
			t.Errorf("missing %q in mixed summary: %s", want, summary)
		}
	}
	if strings.Index(summary, "a-cache") > strings.Index(summary, "z-cache") {
		t.Errorf("unstable root order: %s", summary)
	}
}

func ageTrimEntries(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			aged(t, path, 48*time.Hour)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
