package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func twoRepos(a, b *github) getFunc {
	apis := map[string]*github{"repos/o/a": a, "repos/o/b": b}
	return func(ctx context.Context, path string, out any) error {
		for repo, api := range apis {
			if path == repo || strings.HasPrefix(path, repo+"/") {
				return api.get(ctx, path, out)
			}
		}
		return fmt.Errorf("unexpected repository path %q", path)
	}
}

func TestCombinedRepositoryStatus(t *testing.T) {
	healthy := newGitHub(t, 2, "success", "push")
	broken := newGitHub(t, 3, "failure", "schedule")
	for _, tc := range []struct {
		name   string
		a, b   *github
		code   int
		status string
	}{
		{"both healthy", healthy, healthy, 0, "healthy"},
		{"first degraded", broken, healthy, 1, "degraded"},
		{"second degraded", healthy, broken, 1, "degraded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, stderr := call(t, twoRepos(tc.a, tc.b), "--repo", "o/a,o/b", "--as-of", asOf, "--json")
			var r report
			if err := json.Unmarshal([]byte(out), &r); err != nil {
				t.Fatalf("invalid report: %v, stderr %q", err, stderr)
			}
			if code != tc.code || r.Status != tc.status || len(r.Repos) != 2 ||
				r.Repos[0].Repo != "o/a" || r.Repos[1].Repo != "o/b" ||
				(len(r.Repos[0].Findings) > 0) != (tc.a == broken) ||
				(len(r.Repos[1].Findings) > 0) != (tc.b == broken) {
				t.Errorf("exit %d, report %+v", code, r)
			}
		})
	}
}

func TestActionsStopsBeforeReadingALaterPrivateRepository(t *testing.T) {
	public := newGitHub(t, 3, "failure", "schedule")
	private := newGitHub(t, 0, "", "")
	private.private = true
	t.Setenv("GITHUB_ACTIONS", "true")
	for _, format := range [][]string{nil, {"--json"}} {
		private.asked = nil
		code, out, stderr := call(t, twoRepos(public, private), append([]string{"--repo", "o/a,o/b"}, format...)...)
		if code != 3 || out != "" || strings.Contains(stderr, "o/b") || !slices.Equal(private.asked, []string{"repos/o/b"}) {
			t.Errorf("exit %d, stdout %q, stderr %q, private requests %v", code, out, stderr, private.asked)
		}
	}
}

func TestPartialJobHistoryReportsMissingRuns(t *testing.T) {
	g := newGitHub(t, 2, "success", "push")
	g.workflows = []apiWorkflow{{ID: 7, Path: ".github/workflows/ci.yml", State: "active"}}
	g.fail = fmt.Sprintf("/runs/%d/jobs", g.runs[0].ID)
	args := []string{"--repo", "o/r", "--as-of", asOf}
	code, out, _ := call(t, g.get, args...)
	if code != 0 || !strings.Contains(out, "jobs of 1 run could not be read") {
		t.Errorf("one readable and one missed run: exit %d, output %q", code, out)
	}
	code, out, _ = call(t, g.get, append(args, "--json")...)
	var r struct {
		Status string
		Repos  []struct {
			Repo   string
			Missed int `json:"missed_runs"`
		}
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil || code != 0 || r.Status != "healthy" ||
		len(r.Repos) != 1 || r.Repos[0].Repo != "o/r" || r.Repos[0].Missed != 1 {
		t.Errorf("exit %d, report %q, decode error %v", code, out, err)
	}

	// Removing the only readable run crosses the threshold for an outage.
	g.runs = g.runs[:1]
	code, out, _ = call(t, g.get, args...)
	if code != 2 || !strings.Contains(out, "could not read the jobs of 1 run\n") {
		t.Errorf("only run missed: exit %d, output %q", code, out)
	}
}
