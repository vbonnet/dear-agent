package skilllint_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// skillsDir holds the skills that this repository's own agents load.
const skillsDir = "../../.claude/skills"

// The two commands in hill-climb-judgment decide which version of a skill
// ships. An agent copies them out of the Markdown, so these tests run that same
// text.

var bashBlockRe = regexp.MustCompile("(?s)```bash\n(.*?)```")

// skillCommand returns the one bash block in a skill that contains marker.
func skillCommand(t *testing.T, skill, marker string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(skillsDir, skill, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	// Blocks inside a list are indented; the shell doesn't mind.
	var found []string
	for _, m := range bashBlockRe.FindAllStringSubmatch(string(raw), -1) {
		if strings.Contains(m[1], marker) {
			found = append(found, m[1])
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one bash block with %q in %s, got %d", marker, skill, len(found))
	}
	return found[0]
}

// runBash runs script in a new directory holding files.
func runBash(t *testing.T, script string, files map[string]string, env ...string) (string, error) {
	t.Helper()
	for _, tool := range []string{"bash", "jq", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			// jq-lint.yml asserts that the CI image has jq.
			t.Skipf("%s is not installed", tool)
		}
	}
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), "bash", "-c", script)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestHillClimbScoresAPass(t *testing.T) {
	score := skillCommand(t, "hill-climb-judgment", "--slurpfile p")
	const decisions = `{"id":"a","group":"a","decision":"send-back","reason":"no run"}
{"id":"b","group":"b","decision":"send-back","reason":"no run"}
{"id":"c","group":"c","decision":"merge","reason":""}
{"id":"d","group":"d","decision":"merge","reason":""}
`
	for _, tc := range []struct {
		name, predictions, costs string
		decisions                string // default: decisions above
		want                     string // the result as JSON, or
		wantErr                  string // part of the error
	}{
		{
			name: "counts agreement and adds up the costs",
			predictions: `{"id":"d","decision":"send-back"}
{"id":"c","decision":"merge"}
{"id":"b","decision":"merge"}
{"id":"a","decision":"send-back"}`,
			want: `{"cases":4,"agreed":2,"cost":6,"misses":[
				{"id":"b","pair":"send-back>merge","cost":5},
				{"id":"d","pair":"merge>send-back","cost":1}]}`,
		},
		{
			name: "costs nothing when every prediction agrees",
			predictions: `{"id":"a","decision":"send-back"}
{"id":"b","decision":"send-back"}
{"id":"c","decision":"merge"}
{"id":"d","decision":"merge"}`,
			want: `{"cases":4,"agreed":4,"cost":0,"misses":[]}`,
		},
		{
			name:        "refuses a pass that stopped early",
			predictions: `{"id":"a","decision":"send-back"}`,
			wantErr:     "must cover the same ids once each",
		},
		{
			name:        "refuses an empty pass",
			predictions: "",
			wantErr:     "must cover the same ids once each",
		},
		{
			name: "refuses a prediction for an unknown case",
			predictions: `{"id":"a","decision":"send-back"}
{"id":"b","decision":"send-back"}
{"id":"c","decision":"merge"}
{"id":"d","decision":"merge"}
{"id":"e","decision":"merge"}`,
			wantErr: "must cover the same ids once each",
		},
		{
			name: "refuses two predictions for one case",
			predictions: `{"id":"a","decision":"send-back"}
{"id":"a","decision":"merge"}
{"id":"c","decision":"merge"}
{"id":"d","decision":"merge"}`,
			wantErr: "must cover the same ids once each",
		},
		{
			name: "refuses a case that is listed twice",
			decisions: `{"id":"a","decision":"merge"}
{"id":"a","decision":"send-back"}`,
			predictions: `{"id":"a","decision":"merge"}
{"id":"a","decision":"merge"}`,
			wantErr: "must cover the same ids once each",
		},
		{
			name: "refuses a wrong answer that has no cost",
			predictions: `{"id":"a","decision":"ask me"}
{"id":"b","decision":"send-back"}
{"id":"c","decision":"merge"}
{"id":"d","decision":"merge"}`,
			wantErr: "no cost for send-back>ask me",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.decisions == "" {
				tc.decisions = decisions
			}
			out, err := runBash(t, score, map[string]string{
				"decisions.jsonl": tc.decisions,
				"pass-1.jsonl":    tc.predictions,
				"costs.json":      `{"send-back>merge": 5, "merge>send-back": 1}`,
			}, "predictions=pass-1.jsonl")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(out, tc.wantErr) {
					t.Fatalf("want an error with %q, got err %v and output:\n%s", tc.wantErr, err, out)
				}
				return
			}
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if got, want := canonicalJSON(t, out), canonicalJSON(t, tc.want); got != want {
				t.Errorf("got  %s\nwant %s", got, want)
			}
		})
	}
}

func TestHillClimbSplitKeepsGroupsWhole(t *testing.T) {
	split := skillCommand(t, "hill-climb-judgment", "git hash-object")
	const groups = 200
	var decisions strings.Builder
	for i := range groups * 2 { // two cases in each group
		fmt.Fprintf(&decisions, `{"id":"pr-%d","group":"stack %d","decision":"merge","reason":""}`+"\n", i, i%groups)
	}
	files := map[string]string{"decisions.jsonl": decisions.String()}

	first, err := runBash(t, split, files)
	if err != nil {
		t.Fatalf("%v\n%s", err, first)
	}
	if again, _ := runBash(t, split, files); again != first {
		t.Error("a second run gave another split")
	}
	side := map[string]string{}
	holdout := 0
	for line := range strings.Lines(first) {
		line = strings.TrimSpace(line)
		cut := strings.LastIndex(line, " ")
		if cut < 0 {
			t.Fatalf("no side on line %q", line)
		}
		group, where := line[:cut], line[cut+1:]
		if side[group] != "" {
			t.Errorf("%s is listed twice", group)
		}
		side[group] = where
		switch where {
		case "holdout":
			holdout++
		case "tuning":
		default:
			t.Errorf("%s went to %q", group, where)
		}
	}
	if len(side) != groups {
		t.Errorf("split %d of %d groups", len(side), groups)
	}
	// The skill promises about 3 in 10.
	if holdout < groups*2/10 || holdout > groups*4/10 {
		t.Errorf("%d of %d groups are in the holdout", holdout, groups)
	}
}

func canonicalJSON(t *testing.T, raw string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("%v in:\n%s", err, raw)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
