package ownjobs

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/pkg/benchmarks"
	"github.com/vbonnet/dear-agent/pkg/costtrack"
)

// Config says which tool to run the jobs with, and where things are.
type Config struct {
	// Dir holds the jobs: cases and testdata.
	Dir string
	// Repo is a clone with the full history the jobs start from.
	Repo string
	// Only limits the run to these job ids; empty means all.
	Only []string
	// StateDir keeps each tool's sign-in, warm build caches and patches.
	StateDir string
	Harness  string
	Model    string
	Effort   string
	// AllowAPI lets a tool use a key that is billed per use. Without it a run
	// starts only on a subscription's sign-in.
	AllowAPI bool
	// Rate prices a tool that reports tokens but no cost, in dollars per
	// million tokens. nil looks the model up in pkg/costtrack.
	Rate *costtrack.Pricing
	// Timeout ends one attempt; what is there by then is graded.
	Timeout time.Duration
	// Bridge is the command line that calls RunBridge.
	Bridge []string
}

// Runner loads the jobs and carries them out. It implements both
// benchmarks.TaskLoader and benchmarks.TaskExecutor.
type Runner struct {
	cfg  Config
	jobs []Job
	tool harness
	// outputLimit is how much is kept of what the tool prints.
	outputLimit int64
}

// New reads the jobs and refuses a run that could not be scored: a missing
// commit, a tool with no sign-in, a model with no known price.
func New(ctx context.Context, cfg Config) (*Runner, error) {
	if !slices.Contains(Harnesses(), cfg.Harness) {
		return nil, fmt.Errorf("unknown harness %q; known: %s", cfg.Harness, strings.Join(Harnesses(), ", "))
	}
	for _, dir := range []*string{&cfg.Dir, &cfg.Repo, &cfg.StateDir} {
		absolute, err := filepath.Abs(*dir)
		if err != nil {
			return nil, err
		}
		*dir = absolute
	}
	jobs, err := loadJobs(cfg.Dir)
	if err != nil {
		return nil, err
	}
	if jobs, err = selectJobs(jobs, cfg.Only); err != nil {
		return nil, err
	}
	for _, job := range jobs {
		if _, err := git(ctx, cfg.Repo, "cat-file", "-e", job.BaseCommit+"^{commit}"); err != nil {
			return nil, fmt.Errorf("%s: %s has no commit %s; the jobs need a clone with full history: %w", job.ID, cfg.Repo, job.BaseCommit, err)
		}
	}
	r := &Runner{cfg: cfg, jobs: jobs, outputLimit: captureLimit}
	tool, usesModel := modelHarnesses[cfg.Harness]
	if !usesModel {
		return r, nil
	}
	r.tool = tool
	if cfg.Harness == HarnessCodex && cfg.Rate == nil {
		rate, known := costtrack.PricingTable[cfg.Model]
		if !known {
			return nil, fmt.Errorf("no price for %s: a run would report no cost and no budget would stop it; give its rate", cfg.Model)
		}
		r.cfg.Rate = &rate
	}
	return r, r.checkSignIn(ctx)
}

func selectJobs(jobs []Job, only []string) ([]Job, error) {
	if len(only) == 0 {
		return jobs, nil
	}
	selected := make([]Job, 0, len(only))
	for _, id := range only {
		i := slices.IndexFunc(jobs, func(j Job) bool { return j.ID == id })
		if i < 0 {
			return nil, fmt.Errorf("no job %q", id)
		}
		selected = append(selected, jobs[i])
	}
	return selected, nil
}

// Load lists the jobs as benchmark tasks.
func (r *Runner) Load(_ context.Context, suite benchmarks.Suite, limit int) ([]benchmarks.TaskSpec, error) {
	jobs := r.jobs
	if limit > 0 && limit < len(jobs) {
		jobs = jobs[:limit]
	}
	tasks := make([]benchmarks.TaskSpec, len(jobs))
	for i, job := range jobs {
		tasks[i] = job.task(suite)
	}
	return tasks, nil
}

func (j Job) task(suite benchmarks.Suite) benchmarks.TaskSpec {
	return benchmarks.TaskSpec{ID: j.ID, Suite: suite, Role: j.Role, Prompt: j.Prompt, BaseCommit: j.BaseCommit}
}

// Execute carries out one attempt at one job. An error means the attempt
// could not be scored; a wrong answer is a result that is not solved.
func (r *Runner) Execute(ctx context.Context, task benchmarks.TaskSpec, mode benchmarks.Mode, model string) (benchmarks.TaskResult, error) {
	var result benchmarks.TaskResult
	if mode != benchmarks.ModeRaw {
		return result, fmt.Errorf("own-jobs runs in %s mode only; it has no %s mode to score", benchmarks.ModeRaw, mode)
	}
	i := slices.IndexFunc(r.jobs, func(j Job) bool { return j.ID == task.ID })
	if i < 0 {
		return result, fmt.Errorf("no job %q", task.ID)
	}
	job := r.jobs[i]
	// The result is filed under the task's role, but it's the job that runs.
	if !reflect.DeepEqual(task, job.task(task.Suite)) {
		return result, fmt.Errorf("the task %q differs from the job of that name", task.ID)
	}
	run, err := r.prepare(ctx, job)
	if err != nil {
		return result, fmt.Errorf("prepare: %w", err)
	}
	defer run.remove()

	var used usage
	var attempt attemptLog
	started := time.Now()
	switch r.cfg.Harness {
	case HarnessReference:
		err = r.applyReference(ctx, job, run)
	case HarnessNothing:
	default:
		used, attempt, err = r.askModel(ctx, run, job.Prompt, model)
	}
	result.Duration = time.Since(started)
	result.TokensIn, result.TokensOut, result.CostUSD, result.CostUnknown = used.tokensIn, used.tokensOut, used.costUSD, used.unknown
	result.Metadata = map[string]any{"tokens_cached": used.tokensCached, "models": used.models, "refused_hosts": attempt.refused, "timed_out": attempt.timedOut, "output_cut": attempt.cut}
	// What a failed or interrupted attempt changed is kept too: it shows what
	// went wrong.
	keeping, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	patch, keepErr := r.keepChanges(keeping, job, run)
	if patch != nil {
		result.Metadata["patch"], result.Metadata["patch_cut"] = patch.file.Name(), patch.cut
	}
	if err = errors.Join(err, keepErr); err != nil {
		return result, err
	}
	if patch.size == 0 && r.cfg.Harness != HarnessNothing { // grading "nothing" shows that the check has teeth
		result.Metadata["evaluator_note"] = "empty: nothing was changed"
		return result, nil
	}
	note, err := r.grade(ctx, job, run)
	result.Solved = err == nil && note == ""
	result.Metadata["evaluator_note"] = note
	return result, err
}

type attemptLog struct {
	refused  []string
	timedOut bool
	cut      bool // the tool printed more than was kept
}

func (r *Runner) askModel(ctx context.Context, run workspace, prompt, model string) (usage, attemptLog, error) {
	limited, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()
	iso, env, err := r.toolIsolation(run)
	if err != nil {
		return usage{}, attemptLog{}, err
	}
	argv := append([]string{r.tool.binary}, r.tool.run(model, r.cfg.Effort)...)
	stdout, err := tempCapture(r.outputLimit)
	if err != nil {
		return usage{}, attemptLog{}, err
	}
	defer stdout.file.Close()
	stderr, refused, runErr := iso.run(limited, run.repo, env, prompt, stdout, argv...)
	attempt := attemptLog{refused: refused, timedOut: errors.Is(limited.Err(), context.DeadlineExceeded), cut: stdout.cut}
	settings, err := os.OpenRoot(run.tool) // the attempt may have left links in it
	if err != nil {
		return usage{unknown: true}, attempt, err
	}
	defer settings.Close()
	used, err := r.tool.usage(stdout.reader(), settings.FS(), r.cfg.Rate)
	switch {
	case ctx.Err() != nil:
		err = ctx.Err()
	case !used.answeredBy(model):
		err = fmt.Errorf("asked for %s but %s answered", model, strings.Join(used.models, ", "))
	case attempt.timedOut:
		// Running out of time is the model's doing, so its work is graded. What
		// is wrong with the tool's account stays in the attempt's record.
		err = nil
	case err != nil || runErr != nil:
		err = fmt.Errorf("%w: %s", errors.Join(err, runErr), tail(stderr))
	}
	return used, attempt, errors.Join(err, r.returnSignIn(run))
}

// checkSignIn asks the tool, isolated as it will be for the jobs, how it is
// signed in.
func (r *Runner) checkSignIn(ctx context.Context) error {
	run, err := newWorkspace(r.cfg.StateDir)
	if err != nil {
		return err
	}
	defer run.remove()
	iso, env, err := r.toolIsolation(run)
	if err != nil {
		return err
	}
	var stdout ending
	stderr, _, runErr := iso.run(ctx, run.repo, env, "", &stdout, append([]string{r.tool.binary}, r.tool.signIn...)...)
	if err := r.returnSignIn(run); err != nil {
		return err
	}
	if ctx.Err() != nil {
		runErr = ctx.Err()
	}
	return r.readSignIn(stdout.text, stderr, runErr)
}

// readSignIn accepts only an answer that the tool gave. A tool that isn't
// signed in may say so with its exit status, but any other error means that it
// never started or was stopped.
func (r *Runner) readSignIn(stdout, stderr []byte, runErr error) error {
	said := tail(slices.Concat(stdout, stderr))
	if runErr != nil {
		if status, _ := errors.AsType[*exec.ExitError](runErr); status == nil {
			return fmt.Errorf("ask %s how it is signed in: %w: %s", r.tool.binary, runErr, said)
		}
		said = runErr.Error() + ": " + said
	}
	// The answer comes on one of the two; the other may hold warnings.
	either := func(signedIn func([]byte) bool) bool { return signedIn(stdout) || signedIn(stderr) }
	if either(r.tool.onPlan) || (r.cfg.AllowAPI && either(r.tool.onAPI)) {
		return nil
	}
	help := strings.ReplaceAll(r.tool.signInHelp, "%s", r.toolHome())
	return fmt.Errorf("%s is not signed in with a subscription for the benchmark; %s (it said: %s)", r.tool.binary, help, said)
}

// toolHome is where the tool's sign-in for the benchmark is kept.
func (r *Runner) toolHome() string { return filepath.Join(r.cfg.StateDir, "homes", r.cfg.Harness) }

// lendSignIn copies the sign-in into the attempt's own folder, which holds
// nothing else, so that what one attempt leaves there never reaches another.
func (r *Runner) lendSignIn(run workspace) error {
	if r.tool.signInFile == "" {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(r.toolHome(), r.tool.signInFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(run.tool, r.tool.signInFile), data, 0o600) //nolint:gosec // G703: folder and name are this package's own
}

// returnSignIn keeps the sign-in the tool may have renewed, since a renewal
// can end the old one.
func (r *Runner) returnSignIn(run workspace) error {
	if r.tool.signInFile == "" {
		return nil
	}
	root, err := os.OpenRoot(run.tool)
	if err != nil {
		return err
	}
	defer root.Close()
	data, err := smallFile(root, r.tool.signInFile)
	if err != nil || !json.Valid(data) {
		return nil // the attempt removed or broke its copy; the kept one still stands
	}
	partial := filepath.Join(r.toolHome(), filepath.Base(run.root)+".partial")
	if err := os.WriteFile(partial, data, 0o600); err != nil {
		return err
	}
	return os.Rename(partial, filepath.Join(r.toolHome(), r.tool.signInFile))
}

// toolIsolation lets the coding tool write its workspace and reach its model.
// Its environment is built from nothing, so no other credential of the
// person's comes along.
func (r *Runner) toolIsolation(run workspace) (isolation, []string, error) {
	if err := os.MkdirAll(r.toolHome(), 0o700); err != nil {
		return isolation{}, nil, err
	}
	if err := r.lendSignIn(run); err != nil {
		return isolation{}, nil, err
	}
	iso, env, err := r.jobIsolation(run)
	if err != nil {
		return iso, env, err
	}
	iso.hosts = r.tool.hosts
	for _, program := range iso.bridge[:min(1, len(iso.bridge))] {
		iso.rules[program] = readable
	}
	if err := run.lend(iso.rules, r.tool.binary); err != nil {
		return iso, env, err
	}
	env = append(env, r.tool.homeVar+"="+run.tool)
	passed := []string{r.tool.planVar}
	if r.cfg.AllowAPI {
		passed = append(passed, r.tool.apiVar)
	}
	for _, name := range passed {
		if value := os.Getenv(name); name != "" && value != "" {
			env = append(env, name+"="+value)
		}
	}
	return iso, env, nil
}

// jobIsolation hides the person's files and every copy of the repository's
// later history, and has no network.
func (r *Runner) jobIsolation(run workspace) (isolation, []string, error) {
	iso := isolation{bridge: r.cfg.Bridge, rules: map[string]access{
		os.TempDir(): hidden, "/tmp": hidden, r.cfg.Dir: hidden, r.cfg.Repo: hidden, r.cfg.StateDir: hidden, run.root: writable,
	}}
	home, err := os.UserHomeDir()
	if err != nil {
		return iso, nil, err
	}
	iso.rules[home] = hidden
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	copies, err := git(ctx, r.cfg.Repo, "worktree", "list", "--porcelain")
	if err != nil {
		return iso, nil, err
	}
	for line := range strings.SplitSeq(copies, "\n") {
		if path, ok := strings.CutPrefix(line, "worktree "); ok {
			iso.rules[path] = hidden
		}
	}
	goEnv, err := goPaths(ctx)
	if err != nil {
		return iso, nil, err
	}
	iso.rules[goEnv.root], iso.rules[goEnv.modules] = readable, readable
	// The attempt can't write here, or the programs it left would grade it.
	if err := errors.Join(os.RemoveAll(run.bin), os.Mkdir(run.bin, 0o700)); err != nil {
		return iso, nil, err
	}
	iso.rules[run.bin] = readable
	if err := run.lend(iso.rules, "git"); err != nil {
		return iso, nil, err
	}
	env := []string{
		"PATH=" + strings.Join([]string{run.bin, filepath.Join(goEnv.root, "bin"), os.Getenv("PATH")}, string(os.PathListSeparator)),
		"HOME=" + run.home, "TMPDIR=" + run.temp, "GOCACHE=" + run.goCache, "GOMODCACHE=" + goEnv.modules,
		"GOENV=off", "GOPROXY=off", "GOWORK=off", "GOFLAGS=", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0",
	}
	for _, name := range []string{"LANG", "LC_ALL", "TERM", "USER", "LOGNAME", "SHELL"} {
		if value := os.Getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	return iso, env, nil
}

// lend puts a program on the attempt's PATH and makes readable what it runs
// on: its own file, or its tree of packages if npm installed it, and the
// interpreter its first line names. What else lies next to it stays hidden.
func (w workspace) lend(rules map[string]access, name string) error {
	found, err := exec.LookPath(name)
	if err != nil {
		return err
	}
	target, err := filepath.EvalSymlinks(found)
	if err != nil {
		return err
	}
	// Two scripts can start with the same interpreter.
	if err := os.Symlink(target, filepath.Join(w.bin, filepath.Base(name))); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	runsOn := target
	if packages, _, ok := strings.Cut(target, "/node_modules/"); ok {
		runsOn = filepath.Join(packages, "node_modules")
	}
	rules[runsOn] = readable
	interpreter, err := interpreterOf(target)
	if err != nil || interpreter == "" {
		return err
	}
	return w.lend(rules, interpreter)
}

// interpreterOf reads the program that a script starts with, and returns ""
// for a program that is no script.
func interpreterOf(program string) (string, error) {
	file, err := os.Open(program)
	if err != nil {
		return "", err
	}
	defer file.Close()
	line, err := bufio.NewReader(io.LimitReader(file, 512)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	line, isScript := strings.CutPrefix(line, "#!")
	words := strings.Fields(line)
	if !isScript || len(words) == 0 {
		return "", nil
	}
	if filepath.Base(words[0]) != "env" {
		return words[0], nil
	}
	// env takes flags and settings before the name of the program.
	i := slices.IndexFunc(words[1:], func(word string) bool { return !strings.HasPrefix(word, "-") && !strings.Contains(word, "=") })
	if i < 0 {
		return "", fmt.Errorf("%s names no interpreter", program)
	}
	return words[1+i], nil
}

func tail(output []byte) string {
	text := strings.TrimSpace(string(output))
	return text[max(0, len(text)-500):]
}

func exists(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
