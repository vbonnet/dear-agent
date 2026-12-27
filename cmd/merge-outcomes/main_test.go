package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

// history builds a throwaway repository one squash merge at a time.
type history struct {
	t   *testing.T
	dir string
}

// testNow is the moment every report in these tests is taken. With the default
// flags the current cohort is Nov 1 to Dec 1 and the previous one Oct 2 to Nov 1.
var testNow = time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

func on(month time.Month, day int) time.Time {
	return time.Date(2026, month, day, 12, 0, 0, 0, time.UTC)
}

func newHistory(t *testing.T) *history {
	t.Helper()
	h := &history{t: t, dir: t.TempDir()}
	h.git(nil, "init", "-q", "-b", "main")
	gittest.HardenRepo(t, h.dir)
	h.merge(on(time.January, 1), "Ada", "chore: start", map[string]string{"README.md": "start\n"})
	return h
}

func (h *history) git(env []string, args ...string) []byte {
	h.t.Helper()
	cmd := gittest.Command(h.t, h.dir, args...)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		h.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return out
}

func (h *history) merge(at time.Time, author, subject string, files map[string]string) {
	h.t.Helper()
	for name, content := range files {
		path := filepath.Join(h.dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			h.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			h.t.Fatal(err)
		}
	}
	stamp := at.Format(time.RFC3339)
	h.git(nil, "add", "-A")
	h.git([]string{
		"GIT_AUTHOR_NAME=" + author, "GIT_AUTHOR_EMAIL=a@example.com", "GIT_AUTHOR_DATE=" + stamp,
		"GIT_COMMITTER_NAME=GitHub", "GIT_COMMITTER_EMAIL=noreply@example.com", "GIT_COMMITTER_DATE=" + stamp,
	}, "commit", "-q", "--allow-empty", "-m", subject)
}

func (h *history) report() Report {
	h.t.Helper()
	var stdout, stderr bytes.Buffer
	if code := run(h.t.Context(), []string{"--repo", h.dir, "--ref", "main", "--json"}, testNow, &stdout, &stderr); code != exitOK {
		h.t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var r Report
	if err := json.Unmarshal(stdout.Bytes(), &r); err != nil {
		h.t.Fatal(err)
	}
	return r
}

// fixedBy returns which fixes the report holds against each pull request.
func fixedBy(c Cohort) map[int][]int {
	got := make(map[int][]int)
	for _, f := range c.Followups {
		got[f.PR] = f.FixedBy
	}
	return got
}

func TestFixOfAMergedLineCountsOnceForTheMerge(t *testing.T) {
	h := newHistory(t)
	h.merge(on(time.November, 5), "Ada", "feat: add retries (#1)", map[string]string{"a.go": "one\ntwo\nthree\n"})
	h.merge(on(time.November, 6), "Ada", "feat: something else (#2)", map[string]string{"b.go": "other\n"})
	h.merge(on(time.November, 7), "Ada", "fix(retry): correct two (#3)", map[string]string{"a.go": "one\nTWO\nthree\n"})
	h.merge(on(time.November, 9), "Ada", `Revert "feat: add retries" (#4)`, map[string]string{"a.go": "one\nTWO\n"})

	got := h.report().Current
	if got.Merged != 4 || got.Rate == nil || *got.Rate != 0.25 {
		t.Fatalf("cohort = %+v, want 1 of 4 followed up", got)
	}
	if want := []int{3, 4}; !slices.Equal(fixedBy(got)[1], want) {
		t.Errorf("#1 fixed by %v, want %v", fixedBy(got)[1], want)
	}
	if got.Followups[0].DaysToFix != 2 {
		t.Errorf("first fix after %g days, want 2", got.Followups[0].DaysToFix)
	}
}

func TestChangesThatAreNotFollowupFixes(t *testing.T) {
	tests := []struct {
		name    string
		subject string
		at      time.Time
		files   map[string]string
	}{
		{"a feature rewriting the line", "feat: rework (#9)", on(time.November, 7), map[string]string{"a.go": "one\nTWO\nthree\n"}},
		{"a fix that lands after the settle time", "fix: late (#9)", on(time.November, 20), map[string]string{"a.go": "one\nTWO\nthree\n"}},
		{"a fix with no pull request", "fix: direct push", on(time.November, 7), map[string]string{"a.go": "one\nTWO\nthree\n"}},
		{"a fix that only adds lines", "fix: more (#9)", on(time.November, 7), map[string]string{"a.go": "one\ntwo\nthree\nfour\n"}},
		{"a fix to a comment", "fix: wording (#9)", on(time.November, 7), map[string]string{"c.go": "// new words\n"}},
		{"a fix to a test", "fix: flake (#9)", on(time.November, 7), map[string]string{"a_test.go": "changed\n"}},
		{"a fix to prose", "fix: typo (#9)", on(time.November, 7), map[string]string{"docs/a.md": "changed\n"}},
		{"a sweeping fix that brushes past it", "fix: rename everywhere (#9)", on(time.November, 7),
			map[string]string{"a.go": "one\nTWO\nthree\n", "old.go": strings.Repeat("renamed\n", 9)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHistory(t)
			h.merge(on(time.January, 2), "Ada", "feat: old code (#8)", map[string]string{"old.go": strings.Repeat("name\n", 9)})
			h.merge(on(time.November, 5), "Ada", "feat: add (#1)", map[string]string{
				"a.go": "one\ntwo\nthree\n", "c.go": "// words\n", "a_test.go": "test\n", "docs/a.md": "prose\n",
			})
			h.merge(tt.at, "Ada", tt.subject, tt.files)
			if got := fixedBy(h.report().Current); len(got) != 0 {
				t.Fatalf("follow-ups = %v, want none", got)
			}
		})
	}
}

func TestCohortsLeaveOutUnsettledAndBotMerges(t *testing.T) {
	h := newHistory(t)
	h.merge(on(time.October, 10), "Ada", "feat: earlier (#1)", map[string]string{"a.go": "one\n"})
	h.merge(on(time.October, 11), "Ada", "fix: earlier (#2)", map[string]string{"a.go": "ONE\n"})
	h.merge(on(time.November, 5), "dependabot[bot]", "deps: bump (#3)", map[string]string{"dep.go": "v1\n"})
	h.merge(on(time.November, 6), "Ada", "fix: undo the bump (#4)", map[string]string{"dep.go": "v0\n"})
	h.merge(on(time.December, 5), "Ada", "feat: too recent (#5)", map[string]string{"new.go": "one\n"})
	h.merge(on(time.December, 6), "Ada", "fix: too recent (#6)", map[string]string{"new.go": "ONE\n"})

	r := h.report()
	if r.Current.Merged != 1 || len(r.Current.Followups) != 0 {
		t.Errorf("current = %+v, want only #4 and no follow-ups", r.Current)
	}
	if want := []int{2}; r.Previous.Merged != 2 || !slices.Equal(fixedBy(r.Previous)[1], want) {
		t.Errorf("previous = %+v, want #1 fixed by #2", r.Previous)
	}
}

func TestReadsPathsWithSpacesAndRenames(t *testing.T) {
	h := newHistory(t)
	body := "one\ntwo\nthree\nfour\nfive\nsix\n"
	h.merge(on(time.November, 5), "Ada", "feat: add (#1)", map[string]string{"dir é/a b.go": body})
	h.git(nil, "mv", "dir é/a b.go", "moved.go")
	h.merge(on(time.November, 6), "Ada", "fix: move and correct (#2)", map[string]string{"moved.go": strings.Replace(body, "two", "TWO", 1)})
	if want := []int{2}; !slices.Equal(fixedBy(h.report().Current)[1], want) {
		t.Fatalf("#1 fixed by %v, want %v", fixedBy(h.report().Current)[1], want)
	}
}

func TestARepairTitledFirstCommitDoesNotStopTheReport(t *testing.T) {
	h := &history{t: t, dir: t.TempDir()}
	h.git(nil, "init", "-q", "-b", "main")
	gittest.HardenRepo(t, h.dir)
	h.merge(on(time.November, 4), "Ada", "fix: import corrected sources (#1)", map[string]string{"a.go": "one\n"})
	h.merge(on(time.November, 5), "Ada", "feat: add (#2)", map[string]string{"b.go": "one\n"})
	h.merge(on(time.November, 6), "renovate[bot]", "fix: correct (#3)", map[string]string{"b.go": "ONE\n"})
	got := h.report().Current
	// The repair counts although a bot wrote it, and the bot's own merge doesn't.
	if want := []int{3}; got.Merged != 2 || !slices.Equal(fixedBy(got)[2], want) {
		t.Fatalf("current = %+v, want 2 merged and #2 fixed by %v", got, want)
	}
}

func TestHoldsBehavior(t *testing.T) {
	for path, want := range map[string]bool{
		"cmd/a/main.go": true, "scripts/a.sh": true, "app/package.json": true, ".githooks/test-gates.sh": true, "contest/a.go": true,
		"": false, "a_test.go": false, "src/wire.test.ts": false, "agm/test/e2e/lib/a.sh": false, "tests/githooks/a.sh": false,
		"smoke_test.sh": false, "a/testdata/b.go": false, "go.mod": false, "app/package-lock.json": false, "pnpm-lock.yaml": false, "infra/.terraform.lock.hcl": false, "docs/a.md": false,
	} {
		if got := holdsBehavior(path); got != want {
			t.Errorf("holdsBehavior(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestRunsFromASubdirectoryOrABareClone(t *testing.T) {
	h := newHistory(t)
	h.merge(on(time.November, 5), "Ada", "feat: add (#1)", map[string]string{"dir/a.go": "one\n"})
	h.merge(on(time.November, 6), "Ada", "fix: correct (#2)", map[string]string{"dir/a.go": "ONE\n"})
	bare := filepath.Join(t.TempDir(), "bare.git")
	h.git(nil, "clone", "-q", "--bare", h.dir, bare)
	for _, dir := range []string{filepath.Join(h.dir, "dir"), bare} {
		h.dir = dir
		if want := []int{2}; !slices.Equal(fixedBy(h.report().Current)[1], want) {
			t.Errorf("%s: follow-ups = %v, want #1 fixed by %v", dir, fixedBy(h.report().Current), want)
		}
	}
}

func TestReadsPathsGitQuotes(t *testing.T) {
	h := newHistory(t)
	name := "a\"b\\c\t.go"
	h.merge(on(time.November, 5), "Ada", "feat: add (#1)", map[string]string{name: "one\n"})
	h.merge(on(time.November, 6), "Ada", "fix: correct (#2)", map[string]string{name: "ONE\n"})
	if want := []int{2}; !slices.Equal(fixedBy(h.report().Current)[1], want) {
		t.Fatalf("follow-ups = %v, want #1 fixed by %v", fixedBy(h.report().Current), want)
	}
}

func TestCommitDatesOutOfOrder(t *testing.T) {
	t.Run("a backdated commit does not hide the merges behind it", func(t *testing.T) {
		h := newHistory(t)
		h.merge(on(time.November, 5), "Ada", "feat: add (#1)", map[string]string{"a.go": "one\n"})
		h.merge(on(time.September, 1), "Ada", "chore: backdated (#2)", map[string]string{"b.go": "other\n"})
		h.merge(on(time.November, 6), "Ada", "fix: correct (#3)", map[string]string{"a.go": "ONE\n"})
		got := h.report().Current
		if want := []int{3}; got.Merged != 2 || !slices.Equal(fixedBy(got)[1], want) {
			t.Fatalf("current = %+v, want 2 merged and #1 fixed by #3", got)
		}
	})
	t.Run("a fix dated before what it repairs has no usable gap", func(t *testing.T) {
		h := newHistory(t)
		h.merge(on(time.November, 5), "Ada", "feat: add (#1)", map[string]string{"a.go": "one\n"})
		h.merge(on(time.October, 5), "Ada", "fix: correct (#2)", map[string]string{"a.go": "ONE\n"})
		if got := fixedBy(h.report().Current); len(got) != 0 {
			t.Fatalf("follow-ups = %v, want none", got)
		}
	})
}

func TestBlameFollowsIndentationOnlyWhereItMatters(t *testing.T) {
	for name, want := range map[string]int{"a.yml": 1, "Makefile": 1, "a.go": 0} {
		t.Run(name, func(t *testing.T) {
			h := newHistory(t)
			h.merge(on(time.January, 2), "Ada", "feat: old (#8)", map[string]string{name: "top:\n  key: 1\n"})
			h.merge(on(time.November, 5), "Ada", "feat: re-indent (#1)", map[string]string{name: "top:\nkey: 1\n"})
			h.merge(on(time.November, 6), "Ada", "fix: restore (#2)", map[string]string{name: "top:\n  key: 1\n"})
			if got := fixedBy(h.report().Current); len(got) != want {
				t.Fatalf("follow-ups = %v, want %d", got, want)
			}
		})
	}
}

func TestGoCommentsDoNotDiluteAFix(t *testing.T) {
	doc := "/*\n" + strings.Repeat("old words\n", 9) + "*/\n"
	h := newHistory(t)
	h.merge(on(time.January, 2), "Ada", "docs: old comment (#8)", map[string]string{"a.go": doc})
	h.merge(on(time.November, 5), "Ada", "feat: add (#1)", map[string]string{"a.go": doc + "var x = 1\n"})
	h.merge(on(time.November, 6), "Ada", "fix: correct (#2)", map[string]string{"a.go": strings.ReplaceAll(doc, "old", "new") + "var x = 2\n"})
	if want := []int{2}; !slices.Equal(fixedBy(h.report().Current)[1], want) {
		t.Fatalf("follow-ups = %v, want #1 fixed by %v", fixedBy(h.report().Current), want)
	}
}

func TestGoCodeLines(t *testing.T) {
	source := strings.Join([]string{
		"package a", "", "// line comment", "/* block", "still comment */", "var a = 1 /* trailing */",
		"/* leading */ var b = 2", "var c = `raw", "// not a comment", "`", "//line other.go:90", "var d = 3", "//go:embed a.txt",
	}, "\n")
	var got []int
	for n, code := range goCodeLines([]byte(source)) {
		if code {
			got = append(got, n)
		}
	}
	slices.Sort(got)
	if want := []int{1, 6, 7, 8, 9, 10, 12, 13}; !slices.Equal(got, want) {
		t.Fatalf("code lines = %v, want %v", got, want)
	}
}

// A clone's own settings must not change the figures or make the report run
// commands and write what they produce into the repository.
func TestCloneSettingsDoNotChangeTheReport(t *testing.T) {
	h := newHistory(t)
	h.merge(on(time.January, 2), "Ada", "feat: old (#8)", map[string]string{"a.go": "one\ntwo\nthree\nfour\nfive\n", ".gitattributes": "*.go diff=review\n"})
	h.merge(on(time.November, 4), "Ada", "feat: second line (#1)", map[string]string{"a.go": "one\nTWO\nthree\nfour\nfive\n"})
	h.merge(on(time.November, 5), "Ada", "feat: ends (#2)", map[string]string{"a.go": "ONE\nTWO\nthree\nfour\nFIVE\n"})
	ignored := filepath.Join(t.TempDir(), "ignored")
	if err := os.WriteFile(ignored, h.git(nil, "rev-parse", "HEAD"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.merge(on(time.November, 6), "Ada", "fix: ends (#3)", map[string]string{"a.go": "1\nTWO\nthree\nfour\n5\n"})
	want := map[int][]int{2: {3}}
	if got := fixedBy(h.report().Current); !maps.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("follow-ups = %v, want %v", got, want)
	}

	ran := filepath.Join(t.TempDir(), "ran")
	for _, setting := range [][2]string{
		{"diff.interHunkContext", "10"}, {"diff.mnemonicPrefix", "true"}, {"diff.noprefix", "true"}, {"log.showSignature", "true"},
		{"blame.ignoreRevsFile", ignored},
		{"diff.review.textconv", "touch '" + ran + "'; cat"}, {"diff.review.cachetextconv", "true"},
	} {
		h.git(nil, "config", setting[0], setting[1])
	}
	if got := fixedBy(h.report().Current); !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("follow-ups with other settings = %v, want %v", got, want)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the report ran the clone's text converter")
	}
	if _, err := os.Stat(filepath.Join(h.dir, ".git", "refs", "notes")); err == nil {
		t.Error("the report wrote notes into the repository")
	}
}

func TestMovedSubmoduleDoesNotStopTheReport(t *testing.T) {
	h := newHistory(t)
	// An empty directory is how a submodule looks before it is checked out.
	if err := os.Mkdir(filepath.Join(h.dir, "library"), 0o750); err != nil {
		t.Fatal(err)
	}
	pin := func(commit string) {
		h.git(nil, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat(commit, 40)+",library")
	}
	pin("1")
	h.merge(on(time.November, 5), "Ada", "feat: add (#1)", map[string]string{"a.go": "one\n"})
	pin("2")
	h.merge(on(time.November, 6), "Ada", "fix: update both (#2)", map[string]string{"a.go": "ONE\n"})
	if want := []int{2}; !slices.Equal(fixedBy(h.report().Current)[1], want) {
		t.Fatalf("follow-ups = %v, want #1 fixed by %v", fixedBy(h.report().Current), want)
	}
}

func TestRefIsNeverReadAsAnOption(t *testing.T) {
	h := newHistory(t)
	target := filepath.Join(t.TempDir(), "written")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"--repo", h.dir, "--ref=--output=" + target}, testNow, &stdout, &stderr); code != exitDown {
		t.Errorf("exit = %d, want %d; stdout %q", code, exitDown, stdout.String())
	}
	if _, err := os.Stat(target); err == nil {
		t.Error("the ref made git write a file")
	}
}

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errors.New("no space left") }

func TestUnwrittenReportIsAnError(t *testing.T) {
	h := newHistory(t)
	for _, format := range []string{"--json=false", "--json"} {
		var stderr bytes.Buffer
		if code := run(t.Context(), []string{"--repo", h.dir, "--ref", "main", format}, testNow, fullDisk{}, &stderr); code != exitDown {
			t.Errorf("%s: exit = %d, want %d", format, code, exitDown)
		}
		if !strings.Contains(stderr.String(), "no space left") {
			t.Errorf("%s: stderr = %q, want the write error", format, stderr.String())
		}
	}
}

func TestMarkdownStatesTheRateAndAnEmptyPeriod(t *testing.T) {
	h := newHistory(t)
	h.merge(on(time.November, 5), "Ada", "feat: a|b (#1)", map[string]string{"a.go": "one\n"})
	h.merge(on(time.November, 6), "Ada", "fix: a (#2)", map[string]string{"a.go": "ONE\n"})
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"--repo", h.dir, "--ref", "main"}, testNow, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	for _, want := range []string{
		"1 of the 2 pull requests merged from Nov 1 to Dec 1 (50%) needed a follow-up fix within 14 days.",
		"Before that: No pull requests merged from Oct 2 to Nov 1.",
		`| feat: a\|b (#1) | #2 | 1.0 days |`,
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("missing %q in:\n%s", want, stdout.String())
		}
	}
}

func TestUnreadableHistoryAndUsageErrors(t *testing.T) {
	h := newHistory(t)
	h.merge(on(time.November, 5), "Ada", "feat: a (#1)", map[string]string{"a.go": "one\n"})
	shallow := filepath.Join(t.TempDir(), "shallow")
	h.git(nil, "clone", "-q", "--depth=1", "file://"+h.dir, shallow)

	tests := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"shallow clone", []string{"--repo", shallow, "--ref", "main"}, exitDown, "shallow"},
		{"not a repository", []string{"--repo", t.TempDir()}, exitDown, "not a git repository"},
		{"unknown ref", []string{"--repo", h.dir, "--ref", "nope"}, exitDown, "nope"},
		{"zero window", []string{"--window", "0"}, exitUsage, "must be positive"},
		{"stray argument", []string{"main"}, exitUsage, "positional"},
		{"unknown flag", []string{"--since", "1h"}, exitUsage, "since"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), tt.args, testNow, &stdout, &stderr)
			if code != tt.code || !strings.Contains(stderr.String(), tt.want) || stdout.Len() != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q; want exit %d and %q", code, stdout.String(), stderr.String(), tt.code, tt.want)
			}
		})
	}
}
