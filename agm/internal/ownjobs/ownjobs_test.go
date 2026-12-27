package ownjobs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
			Review: &ReviewCheck{MaxFindings: 1, Defects: []Defect{{RepairedBy: "PR 2", Says: "x", Regions: []Region{{"a.go", 1, 2}}}}},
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
		"tests without files":       func(j *Job) { j.Review, j.Tests = nil, &TestCheck{Packages: []string{"."}, Names: []string{"TestX"}} },
		"lines the wrong way round": func(j *Job) { j.Review.Defects[0].Regions[0].To = 0 },
		"pattern that is not one":   func(j *Job) { j.Review.Defects[0].Says = "(" },
	} {
		job := valid()
		spoil(&job)
		if err := job.validate(dir); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestReviewGrade(t *testing.T) {
	check := ReviewCheck{MaxFindings: 2, Defects: []Defect{{Says: "(?i)fail", Regions: []Region{{"a/b.go", 10, 12}}}}}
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
		"another test fails":       {pass + `{"Action":"pass","Test":"TestB"}`, errors.New("exit 1"), false},
	} {
		if note := testVerdict([]byte(tt.output), nil, []string{"TestA", "TestB"}, tt.err); (note == "") != tt.solved {
			t.Errorf("%s: %q, want solved = %v", name, note, tt.solved)
		}
	}
}

// The outputs here and below are cut from what claude 2.1.358 and codex 0.180.0
// print and log.
func TestUsage(t *testing.T) {
	claude := `{"is_error":false,"subtype":"success","total_cost_usd":0.5,"usage":{"input_tokens":10,"cache_creation_input_tokens":200,"cache_read_input_tokens":3000,"output_tokens":40},"modelUsage":{"claude-sonnet-5-6":{}}}`
	used, err := claudeUsage([]byte(claude), nil, nil)
	if err != nil || used.tokensIn != 3210 || used.tokensCached != 3000 || used.tokensOut != 40 || used.costUSD != 0.5 || used.unknown {
		t.Errorf("claude: %+v, %v", used, err)
	}
	if !used.answeredBy("claude-sonnet-5-6[1m]") || used.answeredBy("claude-fable-5-2") {
		t.Errorf("answeredBy is wrong for %v", used.models)
	}
	limit := `{"is_error":true,"result":"usage limit reached","total_cost_usd":0.5}`
	if used, err := claudeUsage([]byte(limit), nil, nil); err == nil || !strings.Contains(err.Error(), "usage limit") || used.costUSD != 0.5 || used.unknown {
		t.Errorf("claude's own failure: %+v, %v", used, err)
	}
	for _, output := range []string{"", `{"is_error":true,"result":"it broke"}`} {
		if used, err := claudeUsage([]byte(output), nil, nil); err == nil || !used.unknown {
			t.Errorf("claude printed %q: %+v, %v; want an error and an unknown cost", output, used, err)
		}
	}
	turn := `{"type":"turn.completed","usage":{"input_tokens":1000000,"cached_input_tokens":500000,"output_tokens":100000}}` + "\n"
	used, err = codexUsage([]byte("warning: not an event\n"+turn+turn), fstest.MapFS{}, &costtrack.Pricing{Input: 8, CacheRead: 0.4, Output: 40})
	if err != nil || used.tokensIn != 2000000 || used.tokensOut != 200000 || used.costUSD != 16.4 || used.unknown {
		t.Errorf("codex: %+v, %v", used, err)
	}
}

func TestUsageOfACodexTurnThatDidNotFinish(t *testing.T) {
	event := func(kind, rest string) string {
		return `{"type":"event_msg","payload":{"type":"` + kind + `"` + rest + "}}\n"
	}
	count := func(tokens int) string {
		return event("token_count", fmt.Sprintf(`,"info":{"total_token_usage":{"input_tokens":%d,"cached_input_tokens":0,"output_tokens":0}}`, tokens))
	}
	started, empty := event("task_started", ""), event("token_count", `,"info":null`)
	const cut, failed = `{"type":"turn.started"}`, `{"type":"turn.failed","error":{"message":"limit"}}`
	for name, tt := range map[string]struct {
		output  string
		logs    []string
		tokens  int
		unknown bool
	}{
		"interrupted":                    {cut, []string{started + count(1) + count(3) + event("turn_aborted", "")}, 3, false},
		"interrupted in its first":       {cut, []string{started + empty + event("turn_aborted", "")}, 0, true},
		"killed":                         {cut, []string{started + count(1)}, 1, true},
		"killed in its second task":      {cut, []string{started + count(1) + event("task_complete", "") + started}, 1, true},
		"interrupted in its second task": {cut, []string{started + count(2) + event("task_complete", "") + started + count(5) + event("turn_aborted", "")}, 5, false},
		"the same, before it counted":    {cut, []string{started + count(2) + event("task_complete", "") + started + event("turn_aborted", "")}, 2, true},
		"usage limit":                    {failed, []string{started + count(2) + event("task_complete", "")}, 2, false},
		"usage limit before it started":  {failed, []string{started + empty + event("task_complete", "")}, 0, false},
		"started another, which ran on":  {cut, []string{started + count(2) + event("turn_aborted", ""), started + count(4)}, 6, true},
		"started another, which stopped": {cut, []string{started + count(2) + event("turn_aborted", ""), started + count(4) + event("task_complete", "")}, 6, false},
		"no log":                         {failed, nil, 0, true},
	} {
		logs := fstest.MapFS{}
		for i, text := range tt.logs {
			logs[fmt.Sprintf("sessions/2026/12/27/rollout-%d.jsonl", i)] = &fstest.MapFile{Data: []byte(text)}
		}
		used, err := codexUsage([]byte(tt.output), logs, &costtrack.Pricing{Input: 1e6})
		if err == nil || used.tokensIn != tt.tokens || used.costUSD != float64(tt.tokens) || used.unknown != tt.unknown {
			t.Errorf("%s: %+v, %v; want an error, %d tokens and unknown = %v", name, used, err, tt.tokens, tt.unknown)
		}
	}
}

func TestSignIn(t *testing.T) {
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
