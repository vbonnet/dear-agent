package ownjobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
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
	r := &Runner{cfg: cfg, jobs: jobs}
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
		tasks[i] = benchmarks.TaskSpec{ID: job.ID, Suite: suite, Role: job.Role, Prompt: job.Prompt, BaseCommit: job.BaseCommit}
	}
	return tasks, nil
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
	result.TokensIn, result.TokensOut, result.CostUSD = used.tokensIn, used.tokensOut, used.costUSD
	result.Metadata = map[string]any{"tokens_cached": used.tokensCached, "models": used.models, "refused_hosts": attempt.refused, "timed_out": attempt.timedOut}
	if err != nil {
		return result, err
	}
	patch, err := r.changes(ctx, run)
	if err != nil {
		return result, err
	}
	if result.Metadata["patch"], err = r.keepPatch(job, patch); err != nil {
		return result, err
	}
	if strings.TrimSpace(patch) == "" && r.cfg.Harness != HarnessNothing { // grading "nothing" shows that the check has teeth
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
}

func (r *Runner) askModel(ctx context.Context, run workspace, prompt, model string) (usage, attemptLog, error) {
	limited, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()
	iso, env, err := r.toolIsolation(run)
	if err != nil {
		return usage{}, attemptLog{}, err
	}
	argv := append([]string{r.tool.binary}, r.tool.run(model, r.cfg.Effort)...)
	stdout, stderr, refused, runErr := iso.output(limited, run.repo, env, prompt, argv...)
	if err := r.returnSignIn(run); err != nil {
		return usage{}, attemptLog{}, err
	}
	attempt := attemptLog{refused: refused, timedOut: errors.Is(limited.Err(), context.DeadlineExceeded)}
	used, err := r.tool.usage(stdout, r.cfg.Rate)
	switch {
	case ctx.Err() != nil:
		return used, attempt, ctx.Err()
	case attempt.timedOut:
		// Running out of time is the model's doing, so its work is graded.
		return used, attempt, nil
	case err != nil || runErr != nil:
		return used, attempt, fmt.Errorf("%w: %s", errors.Join(err, runErr), tail(stderr))
	case !used.answeredBy(model):
		return used, attempt, fmt.Errorf("asked for %s but %s answered", model, strings.Join(used.models, ", "))
	}
	return used, attempt, nil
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
	stdout, stderr, _, runErr := iso.output(ctx, run.repo, env, "", append([]string{r.tool.binary}, r.tool.signIn...)...)
	if err := r.returnSignIn(run); err != nil {
		return err
	}
	// The answer comes on one of the two; the other may hold warnings.
	either := func(signedIn func([]byte) bool) bool { return signedIn(stdout) || signedIn(stderr) }
	if either(r.tool.onPlan) || (r.cfg.AllowAPI && (either(r.tool.onAPI) || os.Getenv(r.tool.apiVar) != "")) {
		return nil
	}
	said := tail(slices.Concat(stdout, stderr))
	if runErr != nil {
		said = runErr.Error() + ": " + said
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
	data, err := root.ReadFile(r.tool.signInFile)
	if err != nil || !json.Valid(data) {
		return nil // the attempt removed or broke its copy; the kept one still stands
	}
	partial := filepath.Join(r.toolHome(), filepath.Base(run.root)+".partial")
	if err := os.WriteFile(partial, data, 0o600); err != nil { //nolint:gosec // G703: folder and name are this package's own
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
	if err := allowProgram(iso.rules, r.tool.binary); err != nil {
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
	for _, program := range append([]string{"go", "git"}, r.cfg.Bridge[:min(1, len(r.cfg.Bridge))]...) {
		if err := allowProgram(iso.rules, program); err != nil {
			return iso, nil, err
		}
	}
	env := []string{
		"HOME=" + run.home, "TMPDIR=" + run.temp, "GOCACHE=" + run.goCache, "GOMODCACHE=" + goEnv.modules,
		"GOPROXY=off", "GOWORK=off", "GOFLAGS=", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0",
	}
	for _, name := range []string{"PATH", "LANG", "LC_ALL", "TERM", "USER", "LOGNAME", "SHELL"} {
		if value := os.Getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	return iso, env, nil
}

// allowProgram makes a program readable where it is found and where it really
// lives, which for one installed by npm is a tree of packages.
func allowProgram(rules map[string]access, name string) error {
	found, err := exec.LookPath(name)
	if err != nil {
		return err
	}
	target, err := filepath.EvalSymlinks(found)
	if err != nil {
		return err
	}
	rules[filepath.Dir(found)] = max(rules[filepath.Dir(found)], readable)
	folder := filepath.Dir(target)
	if packages, _, ok := strings.Cut(target, "/node_modules/"); ok {
		folder = filepath.Join(packages, "node_modules")
	}
	rules[folder] = max(rules[folder], readable)
	return nil
}

func (r *Runner) keepPatch(job Job, patch string) (string, error) {
	dir := filepath.Join(r.cfg.StateDir, "patches")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(dir, job.ID+"-*.diff")
	if err != nil {
		return "", err
	}
	defer file.Close()
	_, err = file.WriteString(patch)
	return file.Name(), err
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
