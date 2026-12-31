package ops

import (
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

// TestRecordArchiveTrust_RecordsPRRepositoryFromGH checks that the archive
// event pairs the open PR number with the repository gh resolved for it, not
// with the checkout's origin, which in a fork checkout is a different repo.
func TestRecordArchiveTrust_RecordsPRRepositoryFromGH(t *testing.T) {
	setupTrustDir(t)
	dir := t.TempDir()
	orig := archivePRRepository
	t.Cleanup(func() { archivePRRepository = orig })

	var gotDir string
	var gotNum int
	archivePRRepository = func(repoPath string, number int) (string, bool) {
		gotDir, gotNum = repoPath, number
		return "upstream-owner/proj", true
	}
	m := &manifest.Manifest{Name: "forked", SessionID: "sid", WorkingDirectory: dir}
	recordArchiveTrust(m, 42)

	if gotDir != dir || gotNum != 42 {
		t.Errorf("PR repository looked up for %q #%d, want %q #42", gotDir, gotNum, dir)
	}
	events, err := readTrustEvents("forked")
	if err != nil || len(events) != 1 {
		t.Fatalf("events = %+v, %v; want one", events, err)
	}
	if events[0].Repo != "upstream-owner/proj" || events[0].PRNumber != 42 {
		t.Errorf("recorded PR = %q #%d, want upstream-owner/proj #42", events[0].Repo, events[0].PRNumber)
	}
}

func TestRecordArchiveTrust_UnknownPRRepositoryRecordsNoPR(t *testing.T) {
	setupTrustDir(t)
	orig := archivePRRepository
	t.Cleanup(func() { archivePRRepository = orig })
	archivePRRepository = func(string, int) (string, bool) { return "", false }

	recordArchiveTrust(&manifest.Manifest{Name: "nogh", SessionID: "sid", WorkingDirectory: t.TempDir()}, 42)

	events, err := readTrustEvents("nogh")
	if err != nil || len(events) != 1 {
		t.Fatalf("events = %+v, %v; want one", events, err)
	}
	if events[0].Repo != "" || events[0].PRNumber != 0 {
		t.Errorf("recorded PR = %q #%d, want none when the repository is unknown", events[0].Repo, events[0].PRNumber)
	}
}
