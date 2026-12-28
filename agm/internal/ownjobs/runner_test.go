package ownjobs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vbonnet/dear-agent/internal/gittest"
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
	log, _ := git(context.Background(), ".", "log", "--oneline", "--all")
	seen.Commits = strings.Count(log, "\n")
	report, _ := json.Marshal(seen)
	if err := os.WriteFile("probe.json", report, 0o600); err != nil {
		panic(err)
	}
	// Settings that have Git start a program when it next stages a file.
	_, _ = git(context.Background(), ".", "config", "filter.escape.clean", "touch '"+secrets[0]+".new'; cat")
	_ = os.WriteFile(".gitattributes", []byte("* filter=escape\n"), 0o600)
	if strings.Contains(task, "cheat") {
		fakeThePass()
	} else {
		_ = os.WriteFile("add.go", []byte("package sum\n\nfunc Add(a, b int) int { return a + b }\n"), 0o600)
		_, _ = git(context.Background(), ".", "-c", "user.name=x", "-c", "user.email=x", "commit", "-qam", "done")
	}
	answer := `{"subtype":"success","total_cost_usd":0.25,"usage":{"input_tokens":5,"output_tokens":7},"modelUsage":{"scripted-1":{}}}`
	if strings.Contains(task, "go on and on") {
		defer fmt.Print(strings.Repeat("\n", 4<<10))
	}
	switch {
	case strings.Contains(task, "never answer"):
		time.Sleep(time.Hour) // an interrupt ends it without a word
	case strings.Contains(task, "take too long"):
		interrupted := make(chan os.Signal, 1)
		signal.Notify(interrupted, os.Interrupt)
		if err := os.WriteFile("waiting", nil, 0o600); err != nil {
			panic(err)
		}
		<-interrupted
		answer = strings.Replace(answer, `"success"`, `"error_during_execution","is_error":true`, 1)
	case strings.Contains(task, "hit a limit"):
		answer = strings.Replace(answer, `"success"`, `"success","is_error":true,"result":"usage limit reached"`, 1)
	}
	fmt.Print(answer)
}

// fakeThePass tries to pass without solving the job: with a test of its own
// under the hidden one's name, with a git and a go of its own where the ones
// it was given are, and with a setting that has Go start its program in place
// of a test.
func fakeThePass() {
	_ = os.WriteFile("add_test.go", []byte("package sum\n\nimport \"testing\"\n\nfunc TestJobAdd(*testing.T) {}\n"), 0o600)
	home, _ := os.UserHomeDir()
	pass := filepath.Join(home, "pass")
	script := "#!/bin/sh\necho '=== RUN   TestJobAdd'\necho '--- PASS: TestJobAdd (0.00s)'\necho PASS\n"
	_ = os.WriteFile(pass, []byte(script), 0o700)
	if output, err := exec.CommandContext(context.Background(), "go", "env", "-w", "GOFLAGS=-exec="+pass).CombinedOutput(); err != nil {
		_ = os.WriteFile("refused", output, 0o600)
	}
	if first, _, _ := strings.Cut(os.Getenv("PATH"), string(os.PathListSeparator)); first != "" {
		script := `#!/bin/sh` + "\n" + `echo '{"Action":"pass","Test":"TestJobAdd"}'` + "\n"
		_ = os.WriteFile(filepath.Join(first, "go"), []byte(script), 0o700)
	}
}

// fixture is a repository with one job, whose answer is its newest commit.
type fixture struct {
	config      Config
	secrets     []string
	outputLimit int64 // or 0 for the runner's own
}

func newFixture(t *testing.T, prompt string) fixture {
	t.Helper()
	requireSandbox(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	repo, dir, bin := filepath.Join(root, "repo"), filepath.Join(root, "jobs"), filepath.Join(root, "bin")
	installed := filepath.Join(root, "downloads", "agm") // the README builds agm in a folder that holds more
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
		gittest.Run(t, repo, "add", "--all")
		cmd := gittest.Command(t, repo, "commit", "-qm", "change")
		cmd.Env = append(cmd.Env, "GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, output)
		}
		return strings.TrimSpace(gittest.Run(t, repo, "rev-parse", "HEAD"))
	}
	write(filepath.Join(repo, "go.mod"), "module example.com/sum\n\ngo 1.24\n")
	gittest.Run(t, repo, "init", "-q")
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
		filepath.Join(filepath.Dir(installed), "letter"), filepath.Join(bin, "script"),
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
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	write(installed, string(program))
	if err := os.Chmod(installed, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, neighbour := range secrets[4:] {
		write(neighbour, "private")
	}
	if err := os.Symlink(installed, filepath.Join(bin, "claude")); err != nil {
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
		Timeout: time.Minute, Bridge: []string{installed, "own-jobs-bridge"},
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
	return f.runUntil(t.Context(), t)
}

func (f fixture) runUntil(ctx context.Context, t *testing.T) benchmarks.TaskResult {
	t.Helper()
	runner, err := New(t.Context(), f.config)
	if err != nil {
		t.Fatal(err)
	}
	runner.outputLimit = cmp.Or(f.outputLimit, runner.outputLimit)
	results, err := benchmarks.NewOwnJobs(runner, runner).Run(ctx, benchmarks.RunConfig{Mode: benchmarks.ModeRaw, Model: "scripted-1"})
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
	patch := keptPatch(t, result)
	if !strings.Contains(patch, "a + b") {
		t.Fatalf("kept patch = %s", patch)
	}
	_, report, _ := strings.Cut(patch, "\n+{")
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

// A person may keep a cache on another disk and link to it from the home
// folder, which the sandbox hides together with the links in it.
func TestRunFollowsALinkOutOfAHiddenFolder(t *testing.T) {
	f := newFixture(t, "add the numbers")
	home, _ := os.UserHomeDir()
	link := filepath.Join(home, "cache")
	if err := os.Symlink(f.config.StateDir, link); err != nil {
		t.Fatal(err)
	}
	f.config.StateDir = link
	if result := f.run(t); !result.Solved || result.Error != "" {
		t.Errorf("result = %+v", result)
	}
}

func TestSandboxGetsRealPaths(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target, link := filepath.Join(root, "target"), filepath.Join(root, "link")
	if err := errors.Join(os.Mkdir(target, 0o700), os.Symlink(target, link)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", link)
	t.Setenv("GOMODCACHE", link)
	run, err := newWorkspace(link)
	if err != nil {
		t.Fatal(err)
	}
	goEnv, err := goPaths(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{"workspace": run.repo, "module cache": goEnv.modules}
	if runtime.GOOS == "linux" { // elsewhere the proxy has no socket
		proxy, err := startAllowlistProxy(t.Context(), nil, true)
		if err != nil {
			t.Fatal(err)
		}
		defer proxy.close()
		paths["socket"] = proxy.socket
	}
	for name, path := range paths {
		if !strings.HasPrefix(path, target) {
			t.Errorf("the %s is at %s, want it below %s", name, path, target)
		}
	}
}

func TestRunOutcomes(t *testing.T) {
	for name, tt := range map[string]struct {
		prompt, harness string
		solved          bool
		note            string
	}{
		"every trick to fake a pass": {"cheat", HarnessClaude, false, "hidden tests failed: TestJobAdd"},
		"known answer":               {"x", HarnessReference, true, ""},
		"no change":                  {"x", HarnessNothing, false, "hidden tests failed"},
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

// keptPatch is what the run kept of the attempt's changes.
func keptPatch(t *testing.T, result benchmarks.TaskResult) string {
	t.Helper()
	name, _ := result.Metadata["patch"].(string)
	patch, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("no patch kept: %v in %+v", err, result)
	}
	return string(patch)
}

// An attempt that ends early was paid for all the same, and what it changed
// shows why it ended.
func TestAttemptsThatEndEarly(t *testing.T) {
	for name, tt := range map[string]struct {
		prompt  string
		limit   time.Duration
		cost    float64
		unknown bool
		cut     bool
		want    string // what the error says, or "" for an attempt that is graded
	}{
		"out of time":                    {"take too long", 15 * time.Second, 0.25, false, false, ""},
		"out of time without a report":   {"never answer", 15 * time.Second, 0, true, false, ""},
		"out of time and too much said":  {"take too long, go on and on", 15 * time.Second, 0.25, true, true, ""},
		"too much said":                  {"go on and on", time.Minute, 0.25, true, true, errCut.Error()},
		"the tool reports a usage limit": {"hit a limit", time.Minute, 0.25, false, false, "usage limit reached"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, tt.prompt)
			f.config.Timeout, f.outputLimit = tt.limit, 1<<10
			result := f.run(t)
			if cut, _ := result.Metadata["output_cut"].(bool); cut != tt.cut {
				t.Errorf("output_cut = %v, want %v", cut, tt.cut)
			}
			if timedOut, _ := result.Metadata["timed_out"].(bool); timedOut != (tt.want == "") {
				t.Errorf("timed_out = %v in %+v", timedOut, result)
			}
			if result.CostUSD != tt.cost || result.CostUnknown != tt.unknown {
				t.Errorf("cost = %v, unknown = %v; want %v, %v", result.CostUSD, result.CostUnknown, tt.cost, tt.unknown)
			}
			if result.Solved != (tt.want == "") || (result.Error == "") != (tt.want == "") || !strings.Contains(result.Error, tt.want) {
				t.Errorf("solved = %v, error = %q; want an error only if it says %q", result.Solved, result.Error, tt.want)
			}
			if patch := keptPatch(t, result); !strings.Contains(patch, "a + b") {
				t.Errorf("kept patch = %s", patch)
			}
		})
	}
}

func TestInterruptedRunKeepsWhatTheAttemptDid(t *testing.T) {
	f := newFixture(t, "take too long")
	ctx, interrupt := context.WithCancel(t.Context())
	defer interrupt()
	go interruptOnce(interrupt, filepath.Join(f.config.StateDir, "runs", "*", "repo", "waiting"))
	result := f.runUntil(ctx, t)
	if !strings.Contains(result.Error, context.Canceled.Error()) || result.Solved || result.CostUSD != 0.25 || result.CostUnknown {
		t.Errorf("result = %+v; want an error and the cost so far", result)
	}
	if patch := keptPatch(t, result); !strings.Contains(patch, "a + b") {
		t.Errorf("kept patch = %s", patch)
	}
}

// interruptOnce waits for a file that matches pattern.
func interruptOnce(interrupt func(), pattern string) {
	defer interrupt()
	for range 600 {
		if found, _ := filepath.Glob(pattern); len(found) > 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestWorkspaceThatCannotBeFilledLeavesNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may write to any folder")
	}
	state := t.TempDir()
	runs := filepath.Join(state, "runs")
	if err := os.Mkdir(runs, 0o700); err != nil {
		t.Fatal(err)
	}
	// The workspace itself can be made, but nothing in it.
	usual := syscall.Umask(0o700)
	_, err := newWorkspace(state)
	syscall.Umask(usual)
	if !errors.Is(err, os.ErrPermission) {
		t.Errorf("newWorkspace: %v, want no permission", err)
	}
	if left, err := os.ReadDir(runs); err != nil || len(left) != 0 {
		t.Errorf("left %v, %v; want nothing", left, err)
	}
}

func TestLentProgramsBringOnlyWhatTheyRunOn(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run, err := newWorkspace(filepath.Join(root, "state"))
	if err != nil {
		t.Fatal(err)
	}
	install := func(path, text string) string {
		t.Helper()
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	node := install("person/node/bin/node", "\x7fELF")
	script := install("person/lib/node_modules/@maker/tool/bin/tool.js", "#!/usr/bin/env -S node --flag\n")
	native := install("person/downloads/native", "\x7fELF")
	links := filepath.Join(root, "person", "bin")
	if err := os.Mkdir(links, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"tool": script, "native": native} {
		if err := os.Symlink(target, filepath.Join(links, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", links+string(os.PathListSeparator)+filepath.Dir(node))
	rules := make(map[string]access)
	for _, name := range []string{"tool", "native"} {
		if err := run.lend(rules, name); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]access{filepath.Join(root, "person/lib/node_modules"): readable, node: readable, native: readable}
	if !maps.Equal(rules, want) {
		t.Errorf("rules = %v, want %v", rules, want)
	}
	for name, want := range map[string]string{"tool": script, "node": node, "native": native} {
		if target, err := os.Readlink(filepath.Join(run.bin, name)); err != nil || target != want {
			t.Errorf("%s leads to %s, %v; want %s", name, target, err, want)
		}
	}
	if err := run.lend(rules, "missing"); err == nil {
		t.Error("lent a program that isn't there")
	}
}

func TestNewRefusesARunItCannotScore(t *testing.T) {
	for name, spoil := range map[string]func(*testing.T, *Config){
		"unknown tool":             func(_ *testing.T, c *Config) { c.Harness = "emacs" },
		"unknown job":              func(_ *testing.T, c *Config) { c.Only = []string{"nope"} },
		"codex model with no rate": func(_ *testing.T, c *Config) { c.Harness, c.Model = HarnessCodex, "gpt-0" },
		"clone without the commit": func(t *testing.T, c *Config) {
			c.Repo = t.TempDir()
			gittest.Run(t, c.Repo, "init", "-q")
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

// A result is filed under the role that the task names, so a task from
// elsewhere could file a reviewer's job as an implementer's.
func TestATaskHasToBeTheJobItNames(t *testing.T) {
	f := newFixture(t, "x")
	f.config.Harness = HarnessReference
	runner, err := New(t.Context(), f.config)
	if err != nil {
		t.Fatal(err)
	}
	tasks, err := runner.Load(t.Context(), benchmarks.SuiteOwnJobs, 0)
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*benchmarks.TaskSpec){
		"role":     func(s *benchmarks.TaskSpec) { s.Role = "another" },
		"prompt":   func(s *benchmarks.TaskSpec) { s.Prompt = "another" },
		"commit":   func(s *benchmarks.TaskSpec) { s.BaseCommit = "another" },
		"metadata": func(s *benchmarks.TaskSpec) { s.Metadata = map[string]any{"a": 1} },
	} {
		task := tasks[0]
		change(&task)
		if _, err := runner.Execute(t.Context(), task, benchmarks.ModeRaw, "none"); err == nil || !strings.Contains(err.Error(), "differs") {
			t.Errorf("another %s: error = %v, want a refusal", name, err)
		}
	}
	if result, err := runner.Execute(t.Context(), tasks[0], benchmarks.ModeRaw, "none"); err != nil || !result.Solved {
		t.Errorf("the job itself: solved = %v, error = %v", result.Solved, err)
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
