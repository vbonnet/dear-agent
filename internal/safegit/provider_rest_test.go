package safegit

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	cloudHead = "1111111111111111111111111111111111111111"
	cloudBase = "2222222222222222222222222222222222222222"
)

// cloudGH puts a gh on PATH that behaves like one in a cloud session: it
// answers the REST endpoints in replies and refuses everything else, `gh pr`
// and GraphQL included. It returns the path of its call log.
func cloudGH(t *testing.T, replies map[string]string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "with space")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var script strings.Builder
	fmt.Fprintf(&script, "#!/bin/sh\nprintf '%%s\\n' \"$*\" >> '%s/log'\ncase \"$*\" in\n", dir)
	i := 0
	for call, reply := range replies {
		file := filepath.Join(dir, fmt.Sprintf("reply-%d", i))
		if err := os.WriteFile(file, []byte(reply), 0o600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&script, "  %q) cat '%s' ;;\n", call, file)
		i++
	}
	script.WriteString("  *) echo \"HTTP 403: refused: $*\" >&2; exit 1 ;;\nesac\n")
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script.String()), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(cloudSessionEnv, "true")
	return filepath.Join(dir, "log")
}

const (
	callPull    = "api repos/o/r/pulls/7"
	callCommits = "api --paginate --slurp repos/o/r/pulls/7/commits?per_page=100"
	callReviews = "api --paginate --slurp repos/o/r/pulls/7/reviews?per_page=100"
)

func cloudPull(state, mergeState string, merged bool) string {
	return fmt.Sprintf(`{"number":7,"title":"T","html_url":"https://github.com/o/r/pull/7","state":%q,"merged":%t,
		"draft":false,"mergeable":true,"mergeable_state":%q,"base":{"ref":"main"},
		"head":{"ref":"no-such-local-branch","sha":%q,"repo":{"name":"r","owner":{"login":"o"}}}}`,
		state, merged, mergeState, cloudHead)
}

// cloudReplies is a pull request that passes every gate.
func cloudReplies() map[string]string {
	return map[string]string{
		callPull:    cloudPull("open", "clean", false),
		callCommits: `[[{"sha":"` + cloudHead + `","commit":{"committer":{"date":"2026-01-01T00:00:00Z"}}}]]`,
		callReviews: `[[]]`,
	}
}

func cloudDryRun(t *testing.T, change func(map[string]string)) error {
	t.Helper()
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	replies := cloudReplies()
	if change != nil {
		change(replies)
	}
	cloudGH(t, replies)
	return SafeMergeContext(context.Background(), MergeConfig{PRNumber: 7, Repo: "o/r", DryRun: true})
}

// cloudPassed reports whether every gate that reads REST passed. The CI gate
// comes after them and still needs GraphQL.
func cloudPassed(err error) bool {
	return err != nil && strings.HasPrefix(err.Error(), "CI gate: ")
}

// Every gate has to hold in a cloud session, and has to block when its answer
// is missing or incomplete rather than read an omission as a pass.
func TestCloudGates(t *testing.T) {
	set := func(call, reply string) func(map[string]string) {
		return func(r map[string]string) { r[call] = reply }
	}
	tests := []struct {
		name   string
		change func(map[string]string)
		want   string // empty when every gate passes
	}{
		{"everything passes", nil, ""},
		{"only an informational check fails", set(callPull, cloudPull("open", "unstable", false)), ""},
		{"merged", set(callPull, cloudPull("closed", "unknown", true)), "is MERGED"},
		{"closed", set(callPull, cloudPull("closed", "clean", false)), "is CLOSED"},
		{"conflicts", set(callPull, cloudPull("open", "dirty", false)), "CONFLICTS"},
		{"draft", set(callPull, strings.Replace(cloudPull("open", "draft", false), `"draft":false`, `"draft":true`, 1)), "DRAFT"},
		{"reply for another pull request", set(callPull, strings.Replace(cloudPull("open", "clean", false), `"number":7`, `"number":8`, 1)), "not that pull request"},
		{"a pull request that does not say whether it is a draft", set(callPull, strings.Replace(cloudPull("open", "clean", false), `"draft":false,`, "", 1)), "missing its state, draft flag, merge state or base"},
		{"a pull request without its merge state", set(callPull, strings.Replace(cloudPull("open", "clean", false), `"mergeable_state":"clean",`, "", 1)), "missing its state, draft flag, merge state or base"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := cloudDryRun(t, tc.change)
			if tc.want == "" && !cloudPassed(err) {
				t.Fatalf("err = %v, want every gate to pass", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	for _, call := range []string{callPull} {
		t.Run("refused "+call, func(t *testing.T) {
			if err := cloudDryRun(t, func(r map[string]string) { delete(r, call) }); err == nil || cloudPassed(err) {
				t.Fatal("the gates passed without this answer")
			}
		})
		for _, empty := range []string{"null", "{}", "[]", "[null]", "[{}]"} {
			t.Run(empty+" from "+call, func(t *testing.T) {
				if err := cloudDryRun(t, set(call, empty)); err == nil || cloudPassed(err) {
					t.Fatal("the gates passed on an answer that says nothing")
				}
			})
		}
	}
}

// The soak gate may only date the head from a list that has it.
func TestCloudSoakInputs(t *testing.T) {
	commit := func(sha, date string) string {
		return `[[{"sha":"` + sha + `","commit":{"committer":{"date":"` + date + `"}}}]]`
	}
	head := commit(cloudHead, "2026-01-01T00:00:00Z")
	for reply, want := range map[string]string{
		head: "",
		commit(cloudHead, time.Now().UTC().Format(time.RFC3339)): "s old",
		commit(cloudBase, "2026-01-01T00:00:00Z"):                "no entry for head",
		// Over two pages, with the head on the second.
		`[[{"sha":"` + cloudBase + `","commit":{"committer":{"date":"2026-01-01T00:00:00Z"}}}],` + head[1:]: "",
		// A head that is fine beside an entry that is not.
		strings.TrimSuffix(head, "]]") + `,null]]`:                        "missing its SHA or date",
		strings.TrimSuffix(head, "]]") + `,{"sha":"` + cloudBase + `"}]]`: "missing its SHA or date",
		"null": "no pages", "[]": "no pages", "[null]": "has no list", "[[]]": "no entry for head",
	} {
		replies := cloudReplies()
		replies[callCommits] = reply
		cloudGH(t, replies)
		err := checkSoak(7, "o/r", time.Now())
		if (err == nil) != (want == "") || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("commits %s: err = %v, want %q", reply, err, want)
		}
	}
}

func TestRESTReadersCheckTheRepository(t *testing.T) {
	cloudGH(t, cloudReplies())
	for _, repo := range []string{"o", "o/..", "../r", "o/r/x"} {
		if _, err := restReadPull(context.Background(), 7, repo); err == nil || !strings.Contains(err.Error(), "repo") {
			t.Errorf("restReadPull(%q) = %v, want the name refused", repo, err)
		}
	}
}

// REST says some things in its own way, and leaves out the repository of a
// deleted fork.
func TestCloudPRViewTranslates(t *testing.T) {
	for _, tc := range []struct{ old, new, field, want string }{
		{`"mergeable":true`, `"mergeable":null`, "mergeable", `{"mergeable":"UNKNOWN"}`},
		{`"mergeable":true`, `"mergeable":false`, "mergeable", `{"mergeable":"CONFLICTING"}`},
		{`"repo":{"name":"r","owner":{"login":"o"}}`, `"repo":null`, "headRepository,headRepositoryOwner", `{"headRepository":{"name":""},"headRepositoryOwner":{"login":""}}`},
	} {
		replies := cloudReplies()
		replies[callPull] = strings.Replace(replies[callPull], tc.old, tc.new, 1)
		cloudGH(t, replies)
		if got, err := prViewJSON(context.Background(), 7, "o/r", tc.field); err != nil || string(got) != tc.want {
			t.Errorf("%s: prViewJSON() = %s, %v, want %s", tc.new, got, err, tc.want)
		}
	}
	replies := cloudReplies()
	replies[callReviews] = `[[{"user":{"login":"a"},"state":"APPROVED","submitted_at":"2026-01-01T00:00:00Z"}],[{"user":{"login":"b"},"state":"COMMENTED","submitted_at":"2026-01-02T00:00:00Z"}]]`
	cloudGH(t, replies)
	var got reviewerView
	if view, err := prViewJSON(context.Background(), 7, "o/r", "reviews"); err != nil || json.Unmarshal(view, &got) != nil || len(got.Reviews) != 2 {
		t.Errorf("reviews over two pages = %s, %v, want both", view, err)
	}
}

func TestCloudPRViewRefusedReads(t *testing.T) {
	for field, call := range map[string]string{"state": callPull, "commits": callCommits, "reviews": callReviews} {
		replies := cloudReplies()
		delete(replies, call)
		cloudGH(t, replies)
		if view, err := prViewJSON(context.Background(), 7, "o/r", field); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
			t.Errorf("%s without an answer = %s, %v, want GitHub's refusal", field, view, err)
		}
	}
}

// Only the marker a cloud session sets changes the route.
func TestPRViewKeepsCLIElsewhere(t *testing.T) {
	for _, marker := range []string{"", "false", "1"} {
		log := cloudGH(t, map[string]string{"pr view 7 --repo o/r --json state": `{"state":"OPEN"}`})
		t.Setenv(cloudSessionEnv, marker)
		if view, err := prViewJSON(context.Background(), 7, "o/r", "state"); err != nil || string(view) != `{"state":"OPEN"}` {
			calls, _ := os.ReadFile(log)
			t.Errorf("marker %q: view = %s, %v after %s", marker, view, err, calls)
		}
	}
}

func TestCloudPRViewRefusesUnknownField(t *testing.T) {
	cloudGH(t, cloudReplies())
	if out, err := prViewJSON(context.Background(), 7, "o/r", "state,autoMergeRequest"); err == nil {
		t.Fatalf("prViewJSON() = %s, want an error for a field REST does not answer", out)
	}
}

// The expected-reviewer gate is off in this repository but on elsewhere, so its
// input is checked too.
func TestCloudReviewerInputs(t *testing.T) {
	replies := cloudReplies()
	replies[callReviews] = `[[{"user":{"login":"bot[bot]"},"state":"COMMENTED","submitted_at":"2026-01-02T00:00:00Z"},{"user":{"login":"late"},"state":"PENDING"}]]`
	cloudGH(t, replies)
	if err := checkExpectedReviewers(7, "o/r", []ExpectedReviewer{{Login: "bot", RequireNewerThanPush: true}}, time.Now()); err != nil {
		t.Fatalf("a submitted review did not count: %v", err)
	}
	view, err := prViewJSON(context.Background(), 7, "o/r", "reviews")
	if err != nil {
		t.Fatal(err)
	}
	var got reviewerView
	if err := json.Unmarshal(view, &got); err != nil || len(got.Reviews) != 1 {
		t.Fatalf("reviews = %+v, err = %v, want only the submitted one", got.Reviews, err)
	}
	for _, reply := range []string{"null", "[]", "[null]", "[[null]]", "[[{}]]", `[[{"user":{"login":"bot"},"state":"APPROVED"}]]`,
		`[[{"user":{"login":"bot"},"state":"APPROVED","submitted_at":"0001-01-01T00:00:00Z"}]]`} {
		replies[callReviews] = reply
		cloudGH(t, replies)
		if view, err := prViewJSON(context.Background(), 7, "o/r", "reviews"); err == nil {
			t.Errorf("reviews %s read as %s, want an error", reply, view)
		}
	}
}
