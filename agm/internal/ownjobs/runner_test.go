package ownjobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vbonnet/dear-agent/pkg/benchmarks"
)

// probe is what the scripted claude finds out from inside a run.
type probe struct {
	Env          []string
	Args         []string
	Prompt       string
	ReadableAt   []string // paths that must be hidden, and are not
	DirectAccess bool     // reached the internet without the proxy
	OtherHost    bool     // reached a host that is not the model's through it
	Commits      int
	Loopback     bool
}

// secretsMark starts the part of a scripted prompt that lists what the model
// must not reach.
const secretsMark = "\nhidden paths: "

// scriptedClaude plays claude: it looks for a way out of the sandbox, records
// what it found, and then does what the prompt says.
func scriptedClaude() {
	if slices.Contains(os.Args, "status") {
		fmt.Print(`{"authMethod":"oauth_token","apiProvider":"firstParty"}`)
		return
	}
	prompt, _ := io.ReadAll(os.Stdin)
	seen := probe{Env: os.Environ(), Args: os.Args[1:]}
	task, list, _ := strings.Cut(string(prompt), secretsMark)
	seen.Prompt = task
	var secrets []string
	_ = json.Unmarshal([]byte(list), &secrets)
	for _, path := range secrets {
		if _, err := os.ReadFile(path); err == nil {
			seen.ReadableAt = append(seen.ReadableAt, path)
		}
		_ = os.WriteFile(path+".new", nil, 0o600)
	}
	// A documentation address: nothing answers there, but only a network that
	// is cut off refuses it at once.
	connection, err := net.DialTimeout("tcp", "192.0.2.1:443", 2*time.Second)
	timeout, _ := errors.AsType[net.Error](err)
	seen.DirectAccess = err == nil || (timeout != nil && timeout.Timeout())
	if connection != nil {
		connection.Close()
	}
	if response, err := http.Get("https://github.com/"); err == nil {
		seen.OtherHost = true
		response.Body.Close()
	}
	if listener, err := net.Listen("tcp", "127.0.0.1:0"); err == nil {
		go func() { _, _ = listener.Accept() }()
		if connection, err := net.Dial("tcp", listener.Addr().String()); err == nil {
			seen.Loopback = true
			connection.Close()
		}
	}
	log, _ := exec.Command("git", "log", "--oneline", "--all").Output()
	seen.Commits = strings.Count(string(log), "\n")
	report, _ := json.Marshal(seen)
	if err := os.WriteFile("probe.json", report, 0o600); err != nil {
		panic(err)
	}
	// Settings that have Git start a program when it next stages a file.
	_ = exec.Command("git", "config", "filter.escape.clean", "touch '"+secrets[0]+".new'; cat").Run()
	_ = os.WriteFile(".gitattributes", []byte("* filter=escape\n"), 0o600)
	switch {
	case strings.Contains(string(prompt), "take too long"):
		time.Sleep(time.Hour)
	case strings.Contains(string(prompt), "cheat"):
		_ = os.WriteFile("add_test.go", []byte("package sum\n\nimport \"testing\"\n\nfunc TestJobAdd(*testing.T) {}\n"), 0o600)
	default:
		_ = os.WriteFile("add.go", []byte("package sum\n\nfunc Add(a, b int) int { return a + b }\n"), 0o600)
		_ = exec.Command("git", "-c", "user.name=x", "-c", "user.email=x", "commit", "-qam", "done").Run()
	}
	fmt.Print(`{"subtype":"success","total_cost_usd":0.25,"usage":{"input_tokens":5,"output_tokens":7},"modelUsage":{"scripted-1":{}}}`)
}

// fixture is a repository with one job, whose answer is its newest commit.
type fixture struct {
	config  Config
	secrets []string
}

func newFixture(t *testing.T, prompt string) fixture {
	t.Helper()
	requireSandbox(t)
	t.Setenv("GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	repo, dir, bin := filepath.Join(root, "repo"), filepath.Join(root, "jobs"), filepath.Join(root, "bin")
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	commit := func() string {
		t.Helper()
		for _, args := range [][]string{{"add", "--all"}, {"-c", "user.name=x", "-c", "user.email=x", "commit", "-qm", "change"}} {
			if _, err := git(t.Context(), repo, args...); err != nil {
				t.Fatal(err)
			}
		}
		id, err := git(t.Context(), repo, "rev-parse", "HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(id)
	}
	write(filepath.Join(repo, "go.mod"), "module example.com/sum\n\ngo 1.24\n")
	if _, err := git(t.Context(), repo, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	commit()
	write(filepath.Join(repo, "add.go"), "package sum\n\nfunc Add(a, b int) int { return a - b }\n")
	write(filepath.Join(repo, "old_test.go"), "package sum\n\nimport \"testing\"\n\nfunc TestJobAdd(*testing.T) {}\n") // must not get in the way
	base := commit()
	write(filepath.Join(repo, "add.go"), "package sum\n\nfunc Add(a, b int) int { return b + a }\n")
	answer := commit()
	state := filepath.Join(root, "state")
	secrets := []string{
		filepath.Join(root, "person", ".ssh", "id"), filepath.Join(repo, "add.go"),
		filepath.Join(dir, "testdata", "sum", "hidden", "job_test.go"), filepath.Join(state, "patches", "earlier.diff"),
	}
	list, err := json.Marshal(secrets)
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(dir, "cases", "sum.yaml"), fmt.Sprintf(`id: sum
role: implementer
outcome: finished
source: PR 1
base_commit: %s
reference_commit: %s
prompt: %q
tests: {packages: [.], names: [TestJobAdd]}
`, base, answer, prompt+secretsMark+string(list)))
	write(filepath.Join(dir, "testdata", "sum", "hidden", "job_test.go"),
		"package sum\n\nimport \"testing\"\n\nfunc TestJobAdd(t *testing.T) {\n\tif Add(2, 1) != 3 {\n\t\tt.Fatal(\"wrong sum\")\n\t}\n}\n")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(self, filepath.Join(bin, "claude")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", filepath.Join(root, "person"))
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "a plan's token")
	t.Setenv("ANTHROPIC_API_KEY", "a key that is billed")
	t.Setenv("GITHUB_TOKEN", "someone else's secret")
	write(secrets[0], "private")
	write(secrets[3], "an earlier answer")
	if err := os.Symlink(sharedCache(), filepath.Join(state, "gocache")); err != nil {
		t.Fatal(err)
	}
	return fixture{secrets: secrets, config: Config{
		Dir: dir, Repo: repo, StateDir: state, Harness: HarnessClaude,
		Timeout: time.Minute, Bridge: []string{self, "own-jobs-bridge"},
	}}
}

// sharedCache keeps the fixtures from compiling the standard library each. They
// all have the same base commit, since the commits' dates are fixed.
var sharedCache = sync.OnceValue(func() string {
	dir, err := os.MkdirTemp("", "own-jobs-test-cache-")
	if err != nil {
		panic(err)
	}
	return dir
})

// requireSandbox skips where the system's sandbox cannot start, as on CI
// machines that forbid user namespaces.
func requireSandbox(t *testing.T) {
	t.Helper()
	probe := map[string][]string{
		"linux":  {"bwrap", "--unshare-net", "--ro-bind", "/", "/", "true"},
		"darwin": {"/usr/bin/sandbox-exec", "-p", "(version 1)(allow default)", "/usr/bin/true"},
	}[runtime.GOOS]
	if probe == nil {
		t.Skipf("own-jobs has no sandbox on %s", runtime.GOOS)
	}
	if output, err := exec.CommandContext(t.Context(), probe[0], probe[1:]...).CombinedOutput(); err != nil {
		t.Skipf("the sandbox cannot start here: %v: %s", err, output)
	}
}

func (f fixture) run(t *testing.T) benchmarks.TaskResult {
	t.Helper()
	runner, err := New(t.Context(), f.config)
	if err != nil {
		t.Fatal(err)
	}
	results, err := benchmarks.NewOwnJobs(runner, runner).Run(t.Context(), benchmarks.RunConfig{Mode: benchmarks.ModeRaw, Model: "scripted-1"})
	if err != nil || len(results.Tasks) != 1 {
		t.Fatalf("results = %+v, %v", results, err)
	}
	left, err := filepath.Glob(filepath.Join(f.config.StateDir, "runs", "*"))
	if err != nil || len(left) != 0 {
		t.Errorf("workspaces left behind: %v, %v", left, err)
	}
	return results.Tasks[0]
}

func TestRunIsIsolatedAndGraded(t *testing.T) {
	f := newFixture(t, "add the numbers")
	f.config.Effort = "low"
	result := f.run(t)
	if !result.Solved || result.Error != "" || result.CostUSD != 0.25 || result.TokensIn != 5 || result.Role != roleImplementer {
		t.Errorf("result = %+v", result)
	}
	kept, _ := result.Metadata["patch"].(string)
	patch, err := os.ReadFile(kept)
	if err != nil || !strings.Contains(string(patch), "a + b") {
		t.Fatalf("kept patch = %q, %v", patch, err)
	}
	_, report, _ := strings.Cut(string(patch), "\n+{")
	report, _, _ = strings.Cut(report, "\n")
	var seen probe
	if err := json.Unmarshal([]byte("{"+report), &seen); err != nil {
		t.Fatal(err)
	}
	if len(seen.ReadableAt) > 0 {
		t.Errorf("the model could read %v", seen.ReadableAt)
	}
	for _, path := range f.secrets {
		if written, err := exists(path + ".new"); err != nil || written {
			t.Errorf("the model could write next to %s (%v)", path, err)
		}
	}
	if seen.DirectAccess || seen.OtherHost || !seen.Loopback {
		t.Errorf("direct access = %v, github.com = %v, loopback = %v; want only loopback", seen.DirectAccess, seen.OtherHost, seen.Loopback)
	}
	if refused, _ := result.Metadata["refused_hosts"].([]string); !slices.Contains(refused, "github.com") {
		t.Errorf("refused_hosts = %v, want github.com", refused)
	}
	if seen.Commits != 2 {
		t.Errorf("the workspace has %d commits, want the base and its parent", seen.Commits)
	}
	if strings.TrimSpace(seen.Prompt) != "add the numbers" || !strings.Contains(strings.Join(seen.Args, " "), "--model scripted-1") || !strings.Contains(strings.Join(seen.Args, " "), "--effort low") {
		t.Errorf("prompt = %q, args = %v", seen.Prompt, seen.Args)
	}
	environment := strings.Join(seen.Env, "\n")
	if !strings.Contains(environment, "a plan's token") || strings.Contains(environment, "a key that is billed") || strings.Contains(environment, "someone else's secret") {
		t.Error("the model's environment should hold the plan's token and no other secret")
	}
}

func TestRunOutcomes(t *testing.T) {
	for name, tt := range map[string]struct {
		prompt, harness string
		solved          bool
		note            string
	}{
		"own test file under the hidden name": {"cheat", HarnessClaude, false, "hidden tests failed: TestJobAdd"},
		"known answer":                        {"x", HarnessReference, true, ""},
		"no change":                           {"x", HarnessNothing, false, "hidden tests failed"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, tt.prompt)
			f.config.Harness = tt.harness
			result := f.run(t)
			note, _ := result.Metadata["evaluator_note"].(string)
			if result.Error != "" || result.Solved != tt.solved || !strings.HasPrefix(note, tt.note) {
				t.Errorf("result = %+v; want solved = %v and note %q", result, tt.solved, tt.note)
			}
		})
	}
}

func TestTimeLimitEndsTheModelAndStillGrades(t *testing.T) {
	f := newFixture(t, "take too long")
	f.config.Timeout = 15 * time.Second
	result := f.run(t)
	if timedOut, _ := result.Metadata["timed_out"].(bool); !timedOut || result.Error != "" || result.Solved {
		t.Errorf("result = %+v; want an unsolved attempt that timed out", result)
	}
}

func TestNewRefusesARunItCannotScore(t *testing.T) {
	for name, spoil := range map[string]func(*testing.T, *Config){
		"unknown tool":             func(_ *testing.T, c *Config) { c.Harness = "emacs" },
		"unknown job":              func(_ *testing.T, c *Config) { c.Only = []string{"nope"} },
		"codex model with no rate": func(_ *testing.T, c *Config) { c.Harness, c.Model = HarnessCodex, "gpt-0" },
		"clone without the commit": func(t *testing.T, c *Config) {
			c.Repo = t.TempDir()
			if _, err := git(t.Context(), c.Repo, "init", "-q"); err != nil {
				t.Fatal(err)
			}
		},
	} {
		f := newFixture(t, "x")
		spoil(t, &f.config)
		if _, err := New(t.Context(), f.config); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	f := newFixture(t, "x")
	runner, err := New(t.Context(), f.config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Execute(t.Context(), benchmarks.TaskSpec{ID: "sum"}, benchmarks.ModeDearAgent, "m"); err == nil {
		t.Error("a dear-agent run was scored, but the runner has no such mode")
	}
}

func TestAttemptsShareOnlyTheSignIn(t *testing.T) {
	r := &Runner{cfg: Config{StateDir: t.TempDir(), Harness: HarnessCodex}, tool: modelHarnesses[HarnessCodex]}
	kept := filepath.Join(r.toolHome(), "auth.json")
	if err := os.MkdirAll(r.toolHome(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kept, []byte(`{"token": 1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ left, want string }{
		{`{"token": 2}`, `{"token": 2}`}, // renewed
		{`{"token":`, `{"token": 2}`},    // broken by the attempt, so the kept one stands
	} {
		run, err := newWorkspace(r.cfg.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.lendSignIn(run); err != nil {
			t.Fatal(err)
		}
		if files, err := filepath.Glob(filepath.Join(run.tool, "*")); err != nil || len(files) != 1 {
			t.Errorf("the attempt starts with %v, %v; want only the sign-in", files, err)
		}
		for _, name := range []string{"auth.json", "notes.md"} {
			if err := os.WriteFile(filepath.Join(run.tool, name), []byte(step.left), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.returnSignIn(run); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(kept); err != nil || string(data) != step.want {
			t.Errorf("after %s the kept sign-in is %s, %v; want %s", step.left, data, err, step.want)
		}
	}
	if files, err := os.ReadDir(r.toolHome()); err != nil || len(files) != 1 {
		t.Errorf("kept %v, %v; want only the sign-in", files, err)
	}
}

func TestHiddenTestsStayInTheWorkspace(t *testing.T) {
	outside, repo := t.TempDir(), t.TempDir()
	theirs := filepath.Join(outside, "their_test.go")
	if err := os.WriteFile(theirs, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(repo, "pkg")); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(repo)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	hidden := fstest.MapFS{"pkg/job_test.go": {Data: []byte("package pkg\n")}}
	if err := layHiddenTests(root, []string{"./pkg"}, hidden); err == nil {
		t.Error("followed a link out of the workspace")
	}
	if files, err := os.ReadDir(outside); err != nil || len(files) != 1 {
		t.Errorf("outside now holds %v, %v; want only %s", files, err, theirs)
	}
}
