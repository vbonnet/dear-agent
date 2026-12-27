package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestMain lets this binary stand in for gh: `gh pr list --json a,b` prints
// those fields, and only those, of the pull requests in JOB_PRS.
func TestMain(m *testing.M) {
	data, ok := os.LookupEnv("JOB_PRS")
	if !ok {
		os.Exit(m.Run())
	}
	var prs []map[string]any
	if err := json.Unmarshal([]byte(data), &prs); err != nil {
		panic(err)
	}
	var fields []string
	for i, arg := range os.Args {
		if list, ok := strings.CutPrefix(arg, "--json="); ok {
			fields = strings.Split(list, ",")
		} else if arg == "--json" && i+1 < len(os.Args) {
			fields = strings.Split(os.Args[i+1], ",")
		}
	}
	for _, pr := range prs {
		for field := range pr {
			if !slices.Contains(fields, field) {
				delete(pr, field)
			}
		}
	}
	_ = json.NewEncoder(os.Stdout).Encode(prs)
	os.Exit(0)
}

type jobPR struct{ branch, title, body string }

// owners reports, for each id, whether the pull request counts as the bead's
// while it is open and once it is merged. The two must agree.
func owners(t *testing.T, pr jobPR, ids ...string) map[string]bool {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(self, filepath.Join(dir, "gh")); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal([]map[string]any{{
		"number": 9, "headRefName": pr.branch, "title": pr.title, "body": pr.body, "mergedAt": "2026-12-01T00:00:00Z",
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("JOB_PRS", string(data))
	open, err := queryOpenPRs(context.Background(), "owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	merged, err := queryMergedPRs(context.Background(), "owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	owned := make(map[string]bool)
	for _, id := range ids {
		_, done := findMergedEvidence(id, merged)
		if working := inFlightInPR(id, open); working != done {
			t.Errorf("%+v: %s counts as open = %v and as merged = %v", pr, id, working, done)
		}
		owned[id] = done
	}
	return owned
}

func wantOwner(t *testing.T, pr jobPR, owner string, others ...string) {
	t.Helper()
	for id, owned := range owners(t, pr, append(others, owner)...) {
		if owned != (id == owner) {
			t.Errorf("%+v: counts for %s = %v", pr, id, owned)
		}
	}
}

func TestJobChildBranch(t *testing.T) {
	wantOwner(t, jobPR{branch: "workers/ce-6as-10/change", title: "fix a thing"}, "ce-6as.10", "ce-6as", "ce-6as.1", "ce-6as.100")
	wantOwner(t, jobPR{branch: "workers/ce-6as.10/change", title: "fix a thing"}, "ce-6as.10", "ce-6as", "ce-6as.1")
}

func TestJobClosesLine(t *testing.T) {
	wantOwner(t, jobPR{branch: "fix/thing", title: "fix a thing", body: "Summary\n\nCloses ce-xyz.3\n"}, "ce-xyz.3", "ce-xyz", "ce-xyz.30")
	for id, owned := range owners(t, jobPR{branch: "fix/thing", title: "fix a thing", body: "See ce-xyz for the background."}, "ce-xyz") {
		if owned {
			t.Errorf("a mention in the body counts for %s", id)
		}
	}
}

func TestJobTitleAndPlainBranch(t *testing.T) {
	wantOwner(t, jobPR{branch: "workers/ce-bi19/change"}, "ce-bi19", "ce-bi1", "ce-bi19.2")
	wantOwner(t, jobPR{branch: "fix/ce-bi19-retro"}, "ce-bi19", "ce-bi1")
	wantOwner(t, jobPR{branch: "x", title: "feat: a thing (ce-5z0o)"}, "ce-5z0o", "ce-5z0")
}

func TestJobMergedChildDoesNotCloseItsParent(t *testing.T) {
	wantOwner(t, jobPR{branch: "workers/ce-xyz-3/change", title: "fix a thing", body: "Closes ce-xyz.3"}, "ce-xyz.3", "ce-xyz")
}
