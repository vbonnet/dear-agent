package ownjobs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/vbonnet/dear-agent/pkg/costtrack"
)

const casesDir = "../../../evals/own-jobs"

// TestMain also lets this binary stand in for the programs around a run: the
// bridge in the Linux sandbox, and the claude CLI.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "own-jobs-bridge" {
		code, err := RunBridge(context.Background(), os.Args[2:])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			code = 1
		}
		os.Exit(code)
	}
	if filepath.Base(os.Args[0]) == "claude" {
		scriptedClaude()
		os.Exit(0)
	}
	code := m.Run()
	_ = os.RemoveAll(sharedCache())
	os.Exit(code)
}

func TestCasesAreComplete(t *testing.T) {
	jobs, err := loadJobs(casesDir)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]int)
	for _, job := range jobs {
		seen[job.Role]++
		seen[job.Outcome]++
		if job.Tests == nil {
			continue
		}
		var defined []string
		hidden := os.DirFS(job.hiddenFiles(casesDir))
		err := fs.WalkDir(hidden, ".", func(file string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			names, err := testsIn(hidden, file)
			defined = append(defined, names...)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(defined)
		if named := slices.Sorted(slices.Values(job.Tests.Names)); !slices.Equal(named, defined) {
			t.Errorf("%s: names %v, but its hidden files define %v", job.ID, named, defined)
		}
	}
	for _, kind := range []string{roleImplementer, roleReviewer, outcomeFinished, outcomeFailed} {
		if seen[kind] == 0 {
			t.Errorf("no job is %s", kind)
		}
	}
}

// The cases are public. They are written by hand from merged pull requests,
// and nothing from a session or a person's machine belongs in them.
func TestCasesHoldNothingPrivate(t *testing.T) {
	private := regexp.MustCompile(`(?i)/users/|/home/(?:[a-su-z]|t[a-df-z])|[a-z0-9._-]+@[a-z0-9-]+\.[a-z]|\bsk-|ghp_|github_pat|claude\.ai/|session_[0-9a-z]{8}`)
	err := filepath.WalkDir(casesDir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if found := private.Find(data); found != nil {
			t.Errorf("%s holds %q", path, found)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestLoaderReadsOneCompleteCasePerFile(t *testing.T) {
	const testFile = "package x\n\nimport \"testing\"\n\nfunc TestX(t *testing.T) {}\n\nfunc Test(t *testing.T) {}\n\nfunc TestMain(m *testing.M) {}\n\nfunc Testhelper(t *testing.T) {}\n\nfunc (x) TestMethod(t *testing.T) {}\n"
	valid := fmt.Sprintf(`id: a-job
role: implementer
outcome: finished
source: PR 1
base_commit: %s
reference_commit: %s
prompt: Do it
tests: {packages: [., ./internal/x], names: [TestX]}
`, strings.Repeat("a", 40), strings.Repeat("b", 40))
	const tests, review = "tests: {packages: [., ./internal/x], names: [TestX]}\n", "review: {max_findings: 5, defects: [{repaired_by: PR 2, says: [a], regions: [{file: x.go, from: 1, to: 2}]}]}\n"
	named := func(names string) string { return strings.Replace(valid, "[TestX]", names, 1) }
	for name, tt := range map[string]struct {
		text   string
		hidden []string
		want   string // what the refusal names, or "" for a case that loads
	}{
		"test in the root package":       {valid, []string{"x_test.go"}, ""},
		"test in a folder":               {valid, []string{"internal/x/x_test.go"}, ""},
		"the same case twice":            {valid + "---\n" + valid, []string{"x_test.go"}, "one YAML document"},
		"another document":               {valid + "---\nnote: x\n", []string{"x_test.go"}, "one YAML document"},
		"no hidden test":                 {valid, nil, "none in"},
		"name in two packages":           {valid, []string{"x_test.go", "internal/x/x_test.go"}, "TestX is in more than one file"},
		"empty name":                     {named(`[""]`), []string{"x_test.go"}, `named ""`},
		"name of no test":                {named("[TestX, TestY]"), []string{"x_test.go"}, `named "TestY"`},
		"name of a method":               {named("[TestMethod]"), []string{"x_test.go"}, "TestMethod"},
		"name of the setup":              {named("[TestMain]"), []string{"x_test.go"}, "TestMain"},
		"name of a helper":               {named("[Testhelper]"), []string{"x_test.go"}, "Testhelper"},
		"shortest name":                  {named("[Test]"), []string{"x_test.go"}, ""},
		"file for another system":        {valid, []string{"x_plan9_test.go"}, `named "TestX"`},
		"file that Go leaves out":        {valid, []string{"_x_test.go"}, `named "TestX"`},
		"file that is no test":           {valid, []string{"x_test.go", "x.go"}, "x.go is not a test file"},
		"test outside the packages":      {valid, []string{"internal/y/y_test.go"}, "not a test file of a graded package"},
		"package outside the repository": {strings.Replace(valid, "./internal/x", "./../x", 1), []string{"x_test.go"}, "./../x"},
		"package that names no folder":   {strings.Replace(valid, "./internal/x", "internal/x", 1), []string{"x_test.go"}, "internal/x"},
		"implementer with a review":      {strings.Replace(valid, tests, review, 1), nil, "role = implementer"},
		"implementer with both":          {valid + review, []string{"x_test.go"}, "role = implementer"},
		"implementer with neither":       {strings.Replace(valid, tests, "", 1), nil, "role = implementer"},
		"reviewer with tests":            {strings.Replace(valid, "implementer", "reviewer", 1), []string{"x_test.go"}, "role = reviewer"},
		"field that the format lacks":    {valid + "notes: x\n", []string{"x_test.go"}, "notes"},
		"id that is not the file's own":  {strings.Replace(valid, "a-job", "b-job", 1), []string{"x_test.go"}, "b-job"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(file, text string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(dir, "cases", "a-job.yaml"), tt.text)
			for _, id := range []string{"a-job", "b-job"} {
				hidden := filepath.Join(dir, "testdata", id, "hidden")
				if err := os.MkdirAll(hidden, 0o700); err != nil {
					t.Fatal(err)
				}
				for _, file := range tt.hidden {
					write(filepath.Join(hidden, file), testFile)
				}
			}
			jobs, err := loadJobs(dir)
			switch {
			case tt.want == "" && (err != nil || len(jobs) != 1):
				t.Errorf("jobs = %v, %v; want one", jobs, err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Errorf("error = %v, want one that says %q", err, tt.want)
			}
		})
	}
}

func TestJobValidation(t *testing.T) {
	dir := t.TempDir()
	valid := func() Job {
		return Job{
			ID: "a-job", Role: roleReviewer, Outcome: outcomeFailed, Source: "PR 1", Prompt: "Review it",
			BaseCommit: strings.Repeat("a", 40), ReferenceCommit: strings.Repeat("b", 40),
			Review: &ReviewCheck{MaxFindings: 1, Defects: []Defect{{RepairedBy: "PR 2", Says: []string{"x"}, Regions: []Region{{"a.go", 1, 2}}}}},
		}
	}
	if err := valid().validate(dir); err != nil {
		t.Fatalf("valid job refused: %v", err)
	}
	for name, spoil := range map[string]func(*Job){
		"id that leaves the folder": func(j *Job) { j.ID = "../x" },
		"unknown role":              func(j *Job) { j.Role = "poet" },
		"unknown outcome":           func(j *Job) { j.Outcome = "" },
		"no prompt":                 func(j *Job) { j.Prompt = " " },
		"short commit":              func(j *Job) { j.BaseCommit = "abc" },
		"no check":                  func(j *Job) { j.Review = nil },
		"two checks":                func(j *Job) { j.Tests = &TestCheck{} },
		"no reference":              func(j *Job) { j.ReferenceCommit = "" },
		"tests without files": func(j *Job) {
			j.Role, j.Review, j.Tests = roleImplementer, nil, &TestCheck{Packages: []string{"."}, Names: []string{"TestX"}}
		},
		"lines the wrong way round": func(j *Job) { j.Review.Defects[0].Regions[0].To = 0 },
		"lines of no file":          func(j *Job) { j.Review.Defects[0].Regions[0].File = "" },
		"a file written with ./":    func(j *Job) { j.Review.Defects[0].Regions[0].File = "./a.go" },
		"a file written with //":    func(j *Job) { j.Review.Defects[0].Regions[0].File = "a//b.go" },
		"a file by its full path":   func(j *Job) { j.Review.Defects[0].Regions[0].File = "/a.go" },
		"a file outside":            func(j *Job) { j.Review.Defects[0].Regions[0].File = "../a.go" },
		"pattern that is not one":   func(j *Job) { j.Review.Defects[0].Says = []string{"("} },
		"nothing to say":            func(j *Job) { j.Review.Defects[0].Says = nil },
		"empty pattern":             func(j *Job) { j.Review.Defects[0].Says = []string{"x", ""} },
	} {
		job := valid()
		spoil(&job)
		if err := job.validate(dir); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestReviewGrade(t *testing.T) {
	check := ReviewCheck{MaxFindings: 2, Defects: []Defect{{Says: []string{"(?i)fail", "(?i)call"}, Regions: []Region{{"a/b.go", 10, 12}}}}}
	finding := func(file string, line int, problem string) string {
		return fmt.Sprintf(`{"file": %q, "line": %d, "problem": %q}`, file, line, problem)
	}
	hit := finding("./a/b.go", 11, "a failed call counts as done")
	for name, tt := range map[string]struct {
		review string
		solved bool
	}{
		"found":                  {hit, true},
		"found second":           {finding("c.go", 1, "x") + "," + hit, true},
		"beyond the first two":   {finding("c.go", 1, "x") + "," + finding("c.go", 2, "x") + "," + hit, false},
		"right place, not said":  {finding("a/b.go", 11, "unclear name"), false},
		"right place, half said": {finding("a/b.go", 11, "this can fail"), false},
		"far too long":           {finding("a/b.go", 11, strings.Repeat("a failed call ", 100_000)), false},
		"right words, elsewhere": {finding("a/b.go", 13, "a failed call"), false},
		"nothing found":          {"", false},
		"not JSON":               {"{", false},
	} {
		repo := openRepo(t)
		if err := repo.WriteFile(reviewFile, []byte(`{"findings": [`+tt.review+`]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if note, err := check.grade(repo); err != nil || (note == "") != tt.solved {
			t.Errorf("%s: %q, %v; want solved = %v", name, note, err, tt.solved)
		}
	}
	if note, err := check.grade(openRepo(t)); err != nil || note == "" {
		t.Errorf("no file: %q, %v; want it unsolved", note, err)
	}
}

// Each known defect has statements that find it and remarks on the same lines
// that are about something else.
func TestReviewCasesTellTheDefectFromItsNeighbours(t *testing.T) {
	jobs, err := loadJobs(casesDir)
	if err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct{ finds, misses []string }{
		"review-rebase-cooldown": {
			finds: []string{
				"The action is recorded before the error is checked, so a rebase that failed starts the cooldown.",
				"RecordAction stamps LastRebaseAt even when Rebase returns an error.",
				"When the rebase does not succeed, the next try is still skipped for the full window.",
				"A failed attempt starts the cool-down.",
				"The cooldown starts without checking whether the rebase succeeded.",
			},
			misses: []string{
				"The default timeout overrides the explicit configuration value.",
				"The error message does not name the pull request.",
				"A failed checkout leaves the working tree dirty.",
				"The rebase error is logged without its cause.",
				"A successful rebase starts the cooldown as intended.",
			},
		},
		"review-retro-lint": {
			finds: []string{
				"With an absence lookback set, the function returns before it looks at RatchetErrors.",
				"Ratchet failures are ignored in lookback mode, so the scheduled run passes.",
			},
			misses: []string{
				"RatchetErrors should be a slice of errors and not of strings.",
				"Failed retros are ignored when AbsenceLookback is set.",
			},
		},
		"review-bead-closing#0": {
			finds: []string{
				"DONE_WITH_CONCERNS closes the bead as a no-op with nothing merged.",
				"A worker's open concern is lost, because the bead no longer waits for a person.",
			},
			misses: []string{
				"The DONE_WITH_CONCERNS token should be a named constant.",
				"A bead without a merged pull request is closed on the worker's word.",
			},
		},
		"review-bead-closing#1": {
			finds: []string{
				"A merged PR for child bead x-1.2 also matches x-1, so the parent is closed.",
				"The ID is matched as a prefix, so evidence for x-1.2 counts for x-1.",
			},
			misses: []string{
				"The regular expression is compiled for every bead.",
				"The parent context is not passed on.",
			},
		},
	} {
		id, defect, _ := strings.Cut(name, "#")
		job := jobs[slices.IndexFunc(jobs, func(j Job) bool { return j.ID == id })]
		number, _ := strconv.Atoi(defect)
		check := job.Review.Defects[number]
		at := check.Regions[0]
		for found, remarks := range map[bool][]string{true: tt.finds, false: tt.misses} {
			for _, remark := range remarks {
				if check.foundBy(finding{at.File, at.From, remark}) != found {
					t.Errorf("%s: %q finds the defect: %v, want %v", name, remark, !found, found)
				}
			}
		}
	}
}

func TestLongOutputIsCutAndSaysSo(t *testing.T) {
	pass := `{"Action":"pass","Test":"TestA"}` + "\n"
	output, err := tempCapture(int64(len(pass)) + 5)
	if err != nil {
		t.Fatal(err)
	}
	defer output.file.Close()
	for range 2 {
		if n, err := output.Write([]byte(pass)); n != len(pass) || err != nil {
			t.Fatalf("wrote %d, %v; want all of it taken, so that the command goes on", n, err)
		}
	}
	if data, err := io.ReadAll(output.reader()); string(data) != pass+pass[:5] || !errors.Is(err, errCut) {
		t.Errorf("read %q, %v; want what fits and then an error", data, err)
	}
	if note := testVerdict(output.reader(), nil, []string{"TestA"}, nil); !strings.Contains(note, errCut.Error()) {
		t.Errorf("verdict = %q, want it to say that the output was cut", note)
	}
	turn := `{"type":"turn.completed","usage":{"input_tokens":2}}` + "\n"
	cut := io.MultiReader(strings.NewReader(turn), cutReader{})
	if used, err := codexUsage(cut, fstest.MapFS{}, nil); !errors.Is(err, errCut) || !used.unknown || used.tokensIn != 2 {
		t.Errorf("usage = %+v, %v; want at least 2 tokens, and unknown", used, err)
	}
	var last ending
	for range 5 {
		fmt.Fprint(&last, strings.Repeat("x", endingSize))
	}
	fmt.Fprint(&last, "the end")
	if len(last.text) > 2*endingSize+len("the end") || !strings.HasSuffix(string(last.text), "xthe end") {
		t.Errorf("kept %d bytes that end in %q", len(last.text), tail(last.text))
	}
}

func openRepo(t *testing.T) *os.Root {
	t.Helper()
	repo, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { repo.Close() })
	return repo
}

func TestVerdictNeedsEveryNamedTest(t *testing.T) {
	pass := `{"Action":"pass","Test":"TestA"}` + "\n"
	for name, tt := range map[string]struct {
		output string
		err    error
		solved bool
	}{
		"all pass":                 {pass + `{"Action":"pass","Test":"TestB"}`, nil, true},
		"one fails":                {pass + `{"Action":"fail","Test":"TestB"}`, errors.New("exit 1"), false},
		"one is skipped":           {pass + `{"Action":"skip","Test":"TestB"}`, nil, false},
		"ends early with status 0": {pass, nil, false},
		"does not compile":         {`{"Action":"build-fail"}`, errors.New("exit 1"), false},
		"skipped in one package":   {`{"Action":"skip","Package":"a","Test":"TestB"}` + "\n" + pass + `{"Action":"pass","Package":"b","Test":"TestB"}`, nil, false},
		"skipped in another":       {pass + `{"Action":"pass","Package":"b","Test":"TestB"}` + "\n" + `{"Action":"skip","Package":"a","Test":"TestB"}`, nil, false},
		"another test fails":       {pass + `{"Action":"pass","Test":"TestB"}`, errors.New("exit 1"), false},
	} {
		if note := testVerdict(strings.NewReader(tt.output), nil, []string{"TestA", "TestB"}, tt.err); (note == "") != tt.solved {
			t.Errorf("%s: %q, want solved = %v", name, note, tt.solved)
		}
	}
}

// The outputs here and below are cut from what claude 2.1.358 and codex 0.180.0
// print and log.
func TestUsage(t *testing.T) {
	claude := `{"is_error":false,"subtype":"success","total_cost_usd":0.5,"usage":{"input_tokens":10,"cache_creation_input_tokens":200,"cache_read_input_tokens":3000,"output_tokens":40},"modelUsage":{"claude-sonnet-5-6":{}}}`
	used, err := claudeUsage(strings.NewReader(claude), nil, nil)
	if err != nil || used.tokensIn != 3210 || used.tokensCached != 3000 || used.tokensOut != 40 || used.costUSD != 0.5 || used.unknown {
		t.Errorf("claude: %+v, %v", used, err)
	}
	limit := `{"is_error":true,"result":"usage limit reached","total_cost_usd":0.5}`
	if used, err := claudeUsage(strings.NewReader(limit), nil, nil); err == nil || !strings.Contains(err.Error(), "usage limit") || used.costUSD != 0.5 || used.unknown {
		t.Errorf("claude's own failure: %+v, %v", used, err)
	}
	for name, tail := range map[string]io.Reader{
		"cut": cutReader{}, "a second result": strings.NewReader("\n" + claude), "something else": strings.NewReader("\n}"),
	} {
		used, err := claudeUsage(io.MultiReader(strings.NewReader(claude), tail), nil, nil)
		if err == nil || !used.unknown || used.costUSD != 0.5 {
			t.Errorf("claude, result and then %s: %+v, %v; want an error and at least the cost it names", name, used, err)
		}
	}
	if used, err := claudeUsage(strings.NewReader(claude+" \n\n"), nil, nil); err != nil || used.unknown {
		t.Errorf("claude, result and then blank lines: %+v, %v", used, err)
	}
	for _, output := range []string{"", `{"is_error":true,"result":"it broke"}`} {
		if used, err := claudeUsage(strings.NewReader(output), nil, nil); err == nil || !used.unknown {
			t.Errorf("claude printed %q: %+v, %v; want an error and an unknown cost", output, used, err)
		}
	}
	turn := `{"type":"turn.completed","usage":{"input_tokens":1000000,"cached_input_tokens":500000,"output_tokens":100000}}` + "\n"
	used, err = codexUsage(strings.NewReader("warning: not an event\n"+turn+turn), fstest.MapFS{}, &costtrack.Pricing{Input: 8, CacheRead: 0.4, Output: 40})
	if err != nil || used.tokensIn != 2000000 || used.tokensOut != 200000 || used.costUSD != 16.4 || used.unknown {
		t.Errorf("codex: %+v, %v", used, err)
	}
}

func TestAnsweredByTheModelAskedFor(t *testing.T) {
	for reported, asked := range map[string]map[string]bool{
		"claude-sonnet-5-6":          {"claude-sonnet-5-6": true, "claude-sonnet-5-6[1m]": true, "sonnet": true, "opus": false, "claude-sonnet-5": false, "[1m]": false, "": false},
		"claude-sonnet-5-6[1m]":      {"claude-sonnet-5-6": true, "claude-sonnet-5-60": false},
		"claude-sonnet-5-60":         {"claude-sonnet-5-6": false},
		"claude-haiku-4-5-20251001":  {"claude-haiku-4-5": true, "claude-haiku-4-5-20251001": true, "claude-haiku-4": false, "haiku[1m]": true},
		"claude-haiku-4-5-20251002":  {"claude-haiku-4-5-20251001": false},
		"us.claude-sonnet-5-6-turbo": {"claude-sonnet-5-6": false},
	} {
		for model, want := range asked {
			if got := (usage{models: []string{"another", reported}}).answeredBy(model); got != want {
				t.Errorf("%q answers for %q: %v, want %v", reported, model, got, want)
			}
		}
	}
	if !(usage{}).answeredBy("any") {
		t.Error("a tool that names no model is refused")
	}
}

func TestUsageCodexDidNotPrint(t *testing.T) {
	event := func(kind, rest string) string {
		return `{"type":"event_msg","payload":{"type":"` + kind + `"` + rest + "}}\n"
	}
	count := func(tokens int) string {
		return event("token_count", fmt.Sprintf(`,"info":{"total_token_usage":{"input_tokens":%d,"cached_input_tokens":0,"output_tokens":0}}`, tokens))
	}
	started, empty := event("task_started", ""), event("token_count", `,"info":null`)
	const (
		cut       = `{"type":"turn.started"}` + "\n"
		failed    = cut + `{"type":"turn.failed","error":{"message":"limit"}}`
		finished  = cut + `{"type":"turn.completed","usage":{"input_tokens":2}}` + "\n"
		uncounted = cut + `{"type":"turn.completed"}` + "\n"
	)
	stopped := started + count(2) + event("task_complete", "") + started + count(5) + event("turn_aborted", "")
	for name, tt := range map[string]struct {
		output  string
		logs    []string
		tokens  int
		unknown bool
		fine    bool // the tool did not fail
	}{
		"cut short after a turn":         {finished + cut, []string{stopped}, 5, false, false},
		"the same without a log":         {finished + cut, nil, 2, true, false},
		"the same with an older log":     {finished + cut, []string{started + count(1) + event("task_complete", "")}, 2, true, false},
		"finished without a count":       {uncounted, []string{started + count(4) + event("task_complete", "")}, 4, false, true},
		"the same without a log at all":  {uncounted, nil, 0, true, true},
		"no count for the first of two":  {uncounted + finished, nil, 2, true, true},
		"a count of null":                {cut + `{"type":"turn.completed","usage":null}`, nil, 0, true, true},
		"a count of zero":                {cut + `{"type":"turn.completed","usage":{"input_tokens":0}}`, nil, 0, false, true},
		"interrupted":                    {cut, []string{started + count(1) + count(3) + event("turn_aborted", "")}, 3, false, false},
		"interrupted in its first":       {cut, []string{started + empty + event("turn_aborted", "")}, 0, true, false},
		"killed":                         {cut, []string{started + count(1)}, 1, true, false},
		"killed in its second task":      {cut, []string{started + count(1) + event("task_complete", "") + started}, 1, true, false},
		"interrupted in its second task": {cut, []string{started + count(2) + event("task_complete", "") + started + count(5) + event("turn_aborted", "")}, 5, false, false},
		"the same, before it counted":    {cut, []string{started + count(2) + event("task_complete", "") + started + event("turn_aborted", "")}, 2, true, false},
		"usage limit":                    {failed, []string{started + count(2) + event("task_complete", "")}, 2, false, false},
		"usage limit before it started":  {failed, []string{started + empty + event("task_complete", "")}, 0, false, false},
		"started another, which ran on":  {cut, []string{started + count(2) + event("turn_aborted", ""), started + count(4)}, 6, true, false},
		"started another, which stopped": {cut, []string{started + count(2) + event("turn_aborted", ""), started + count(4) + event("task_complete", "")}, 6, false, false},
		"no log":                         {failed, nil, 0, true, false},
	} {
		logs := fstest.MapFS{}
		for i, text := range tt.logs {
			logs[fmt.Sprintf("sessions/2026/12/27/rollout-%d.jsonl", i)] = &fstest.MapFile{Data: []byte(text)}
		}
		used, err := codexUsage(strings.NewReader(tt.output), logs, &costtrack.Pricing{Input: 1e6})
		if (err == nil) != tt.fine || used.tokensIn != tt.tokens || used.costUSD != float64(tt.tokens) || used.unknown != tt.unknown {
			t.Errorf("%s: %+v, %v; want %d tokens, unknown = %v and an error unless %v", name, used, err, tt.tokens, tt.unknown, tt.fine)
		}
	}
}

func TestSignIn(t *testing.T) {
	t.Setenv("CODEX_API_KEY", "")
	for output, want := range map[string]struct{ plan, api bool }{
		`{"authMethod":"oauth_token","apiProvider":"firstParty"}`: {true, true},
		`{"authMethod":"api_key","apiProvider":"firstParty"}`:     {false, true},
		`{"authMethod":"none","apiProvider":"firstParty"}`:        {false, false},
		`{"authMethod":"third_party","apiProvider":"vertex"}`:     {false, false},
		`error: unknown command`:                                  {false, false},
	} {
		tool := modelHarnesses[HarnessClaude]
		if tool.onPlan([]byte(output)) != want.plan || tool.onAPI([]byte(output)) != want.api {
			t.Errorf("claude %s: want %+v", output, want)
		}
	}
	for output, want := range map[string]struct{ plan, api bool }{
		"Logged in using ChatGPT":    {true, true},
		"Logged in using an API key": {false, true},
		"Not logged in":              {false, false},
	} {
		tool := modelHarnesses[HarnessCodex]
		if tool.onPlan([]byte(output)) != want.plan || tool.onAPI([]byte(output)) != want.api {
			t.Errorf("codex %s: want %+v", output, want)
		}
	}
}

func TestSignInNeedsAnAnswer(t *testing.T) {
	exit := exec.CommandContext(t.Context(), "sh", "-c", "exit 1").Run()
	const none, key = `{"authMethod":"none","apiProvider":"firstParty"}`, `{"authMethod":"api_key","apiProvider":"firstParty"}`
	const plan = `{"authMethod":"oauth_token","apiProvider":"firstParty"}`
	for name, tt := range map[string]struct {
		harness, output string
		err             error
		allowAPI        bool
		want            string // what the refusal says, or "" for a sign-in that will do
	}{
		"plan":                          {HarnessClaude, plan, nil, false, ""},
		"key that is not allowed":       {HarnessClaude, key, nil, false, "not signed in with a subscription"},
		"key":                           {HarnessClaude, key, nil, true, ""},
		"no sign-in":                    {HarnessClaude, none, exit, true, "exit status 1"},
		"plan, but the program is gone": {HarnessClaude, plan, exec.ErrNotFound, false, exec.ErrNotFound.Error()},
		"plan, but the run is over":     {HarnessClaude, plan, context.Canceled, true, context.Canceled.Error()},
		"key only Codex's runs use":     {HarnessCodex, "Not logged in", exit, true, ""},
		"that key, not allowed":         {HarnessCodex, "Not logged in", exit, false, "exit status 1"},
		"that key, never started":       {HarnessCodex, "", exec.ErrNotFound, true, exec.ErrNotFound.Error()},
		"that key, no sandbox":          {HarnessCodex, "bwrap: No permissions to create new namespace", exit, true, "No permissions"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("CODEX_API_KEY", "a key")
			r := &Runner{cfg: Config{Harness: tt.harness, AllowAPI: tt.allowAPI}, tool: modelHarnesses[tt.harness]}
			err := r.readSignIn(nil, []byte(tt.output), tt.err)
			if (err == nil) != (tt.want == "") || (err != nil && !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestDeepestRuleWins(t *testing.T) {
	home := t.TempDir()
	tool, secret := filepath.Join(home, "tool"), filepath.Join(home, "tool", "secret")
	if err := os.MkdirAll(secret, 0o700); err != nil {
		t.Fatal(err)
	}
	rules, err := resolvedRules(map[string]access{secret: hidden, home: hidden, tool: readable, filepath.Join(home, "gone"): writable})
	if err != nil || len(rules) != 3 {
		t.Fatalf("rules = %v, %v; want three", rules, err)
	}
	for name, rendered := range map[string]string{"bwrap": strings.Join(bwrapArgs(rules, home), " "), "seatbelt": seatbeltProfile(rules)} {
		parent, child, grandchild := strings.Index(rendered, rules[0].path), strings.Index(rendered, rules[1].path), strings.Index(rendered, rules[2].path)
		if parent < 0 || parent >= child || child >= grandchild {
			t.Errorf("%s does not order the rules from the shallowest: %s", name, rendered)
		}
	}
}

func TestProxyReachesOnlyItsHosts(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "the model") }))
	defer upstream.Close()
	proxy, err := startAllowlistProxy(t.Context(), []string{"model.example"}, false)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.close()
	proxy.dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
	}
	client := upstream.Client()
	transport := client.Transport.(*http.Transport)
	transport.TLSClientConfig.ServerName = "example.com" // the name in httptest's certificate
	transport.Proxy = func(r *http.Request) (*url.URL, error) { return r.URL.Parse("http://" + proxy.address) }
	for address, want := range map[string]bool{
		"https://model.example/": true, "https://github.com/": false, "https://model.example.evil.example/": false,
		"https://model.example:8443/": false, "http://model.example/": false,
	} {
		response, err := client.Get(address)
		reached := err == nil && response.StatusCode == http.StatusOK
		if err == nil {
			response.Body.Close()
		}
		if reached != want {
			t.Errorf("%s: reached = %v, want %v (%v)", address, reached, want, err)
		}
	}
	if refused := proxy.refusedHosts(); !slices.Contains(refused, "github.com") {
		t.Errorf("refused = %v, want github.com in it", refused)
	}
}
