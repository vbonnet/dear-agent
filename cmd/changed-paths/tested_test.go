package main

import (
	"bytes"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	pushSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	headSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func checkRun(name, conclusion string, app int) string {
	return fmt.Sprintf(`{"name":%q,"conclusion":%q,"app":{"id":%d}}`, name, conclusion, app)
}

func checkRuns(runs ...string) string {
	return fmt.Sprintf(`{"total_count":%d,"check_runs":[%s]}`, len(runs), strings.Join(runs, ","))
}

func TestMacIsSkippedOnlyForFilesThatPassedOnTheirPullRequest(t *testing.T) {
	const (
		pulls  = "/repos/o/r/commits/" + pushSHA + "/pulls"
		pushed = "/repos/o/r/git/commits/" + pushSHA
		tested = "/repos/o/r/git/commits/" + headSHA
		checks = "/repos/o/r/commits/" + headSHA + "/check-runs"
	)
	shard1 := checkRun("Tests (macos-latest, 1 of 2)", "success", actionsAppID)
	shard2 := checkRun("Tests (macos-latest, 2 of 2)", "success", actionsAppID)
	required := checkRun(macRequiredCheck, "success", actionsAppID)
	other := checkRun("Tests (ubuntu-latest, 1 of 2)", "failure", actionsAppID)

	for _, tc := range []struct {
		name   string
		change map[string]string // answers that differ; "" means a refusal
		token  string
		want   string
	}{
		{name: "same files, tested", token: "t", want: linuxOnly},
		{name: "no token", want: bothSystems},
		{name: "a direct push", token: "t", change: map[string]string{pulls: `[]`}, want: bothSystems},
		{name: "an open pull request holds the commit", token: "t", change: map[string]string{pulls: `[{"number":7,"merge_commit_sha":"` + pushSHA + `","head":{"sha":"` + headSHA + `"}}]`}, want: bothSystems},
		{name: "another merge commit", token: "t", change: map[string]string{pulls: `[{"number":7,"merged_at":"2026-12-29T18:15:35Z","merge_commit_sha":"c","head":{"sha":"` + headSHA + `"}}]`}, want: bothSystems},
		{name: "other files", token: "t", change: map[string]string{tested: `{"sha":"` + headSHA + `","tree":{"sha":"other"}}`}, want: bothSystems},
		{name: "answer for another commit", token: "t", change: map[string]string{tested: `{"sha":"c","tree":{"sha":"tree"}}`}, want: bothSystems},
		{name: "a failed shard", token: "t", change: map[string]string{checks: checkRuns(shard1, checkRun("Tests (macos-latest, 2 of 2)", "failure", actionsAppID), required)}, want: bothSystems},
		{name: "a running shard", token: "t", change: map[string]string{checks: checkRuns(shard1, checkRun("Tests (macos-latest, 2 of 2)", "", actionsAppID), required)}, want: bothSystems},
		{name: "documentation only", token: "t", change: map[string]string{checks: checkRuns(required)}, want: bothSystems},
		{name: "no required check", token: "t", change: map[string]string{checks: checkRuns(shard1, shard2)}, want: bothSystems},
		{name: "another app's checks", token: "t", change: map[string]string{checks: checkRuns(checkRun("Tests (macos-latest, 1 of 2)", "success", 1), checkRun(macRequiredCheck, "success", 1))}, want: bothSystems},
		{name: "a second page of checks", token: "t", change: map[string]string{checks: `{"total_count":101,"check_runs":[` + shard1 + `,` + shard2 + `,` + required + `]}`}, want: bothSystems},
		{name: "refused pulls", token: "t", change: map[string]string{pulls: ""}, want: bothSystems},
		{name: "refused tree", token: "t", change: map[string]string{pushed: ""}, want: bothSystems},
		{name: "refused checks", token: "t", change: map[string]string{checks: ""}, want: bothSystems},
		{name: "broken answer", token: "t", change: map[string]string{checks: "{"}, want: bothSystems},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answers := map[string]string{
				pulls:  `[{"number":7,"merged_at":"2026-12-29T18:15:35Z","merge_commit_sha":"` + pushSHA + `","head":{"sha":"` + headSHA + `"}}]`,
				pushed: `{"sha":"` + pushSHA + `","tree":{"sha":"tree"}}`,
				tested: `{"sha":"` + headSHA + `","tree":{"sha":"tree"}}`,
				checks: checkRuns(shard1, shard2, required, other),
			}
			maps.Copy(answers, tc.change)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if answers[r.URL.Path] == "" || r.Header.Get("Authorization") != "Bearer t" {
					http.Error(w, "refused", http.StatusForbidden)
					return
				}
				fmt.Fprint(w, answers[r.URL.Path])
			}))
			defer server.Close()
			output := filepath.Join(t.TempDir(), "output")
			t.Setenv("GITHUB_OUTPUT", output)
			t.Setenv("GITHUB_API_URL", server.URL)
			t.Setenv("GITHUB_REPOSITORY", "o/r")
			t.Setenv("GITHUB_SHA", pushSHA)
			t.Setenv("GH_TOKEN", tc.token)

			var log bytes.Buffer
			if err := runTestedOnPR(&log); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != "systems="+tc.want+"\n" {
				t.Errorf("wrote %q, want %s: %s", got, tc.want, &log)
			}
		})
	}
}
