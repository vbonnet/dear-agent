package ownjobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// workspace is the folder tree one attempt owns.
type workspace struct {
	root, repo, home, temp, goCache string
	tool                            string // the coding tool's settings and sign-in
	bin                             string // links to the programs an attempt is lent
	base                            string
}

func newWorkspace(stateDir string) (workspace, error) {
	var w workspace
	runs := filepath.Join(stateDir, "runs")
	if err := os.MkdirAll(runs, 0o700); err != nil {
		return w, err
	}
	root, err := os.MkdirTemp(runs, "run-")
	if err != nil {
		return w, err
	}
	if root, err = realPath(root); err != nil {
		return w, errors.Join(err, os.RemoveAll(root))
	}
	w = workspace{
		root: root, repo: filepath.Join(root, "repo"), home: filepath.Join(root, "home"),
		temp: filepath.Join(root, "tmp"), goCache: filepath.Join(root, "gocache"),
		tool: filepath.Join(root, "tool"), bin: filepath.Join(root, "bin"),
	}
	for _, dir := range []string{w.repo, w.home, w.temp, w.tool, w.bin} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			w.remove()
			return w, err
		}
	}
	return w, nil
}

func (w workspace) remove() { _ = os.RemoveAll(w.root) }

// prepare checks the job's base commit out into a new repository that holds
// that commit and the one before it, and nothing that came later.
func (r *Runner) prepare(ctx context.Context, job Job) (workspace, error) {
	run, err := newWorkspace(r.cfg.StateDir)
	if err != nil {
		return run, err
	}
	run.base = job.BaseCommit
	for _, args := range [][]string{
		{"init", "--quiet", "--template="},
		{
			"fetch", "--quiet", "--no-tags", "--depth=2",
			"--upload-pack=git -c uploadpack.allowAnySHA1InWant=true upload-pack", "file://" + r.cfg.Repo, job.BaseCommit,
		},
		{"-c", "core.hooksPath=" + os.DevNull, "checkout", "--quiet", "-b", "main", job.BaseCommit},
	} {
		if _, err := git(ctx, run.repo, args...); err != nil {
			run.remove()
			return run, err
		}
	}
	if err := r.warmCache(ctx, job, run); err != nil {
		run.remove()
		return run, err
	}
	if err := r.freshCache(job, run); err != nil {
		run.remove()
		return run, err
	}
	return run, nil
}

// warmCache compiles the job's packages once, with the network, so that every
// attempt starts from the same build cache and can work without one.
func (r *Runner) warmCache(ctx context.Context, job Job, run workspace) error {
	done, err := exists(r.warmCacheDir(job))
	if err != nil || done {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(r.warmCacheDir(job)), 0o700); err != nil {
		return err
	}
	// What Go compiles depends on where the modules are, so they have to be
	// where the attempt finds them.
	goEnv, err := goPaths(ctx)
	if err != nil {
		return err
	}
	// Another run may be warming the same job; the first to finish wins.
	building, err := os.MkdirTemp(filepath.Dir(r.warmCacheDir(job)), "partial-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(building)
	steps := [][]string{{"mod", "download"}}
	if job.Tests != nil {
		steps = append(steps, append([]string{"test", "-run=^$", "-vet=off"}, job.Tests.Packages...))
	}
	for _, args := range steps {
		cmd := exec.CommandContext(ctx, "go", args...)
		cmd.Dir, cmd.Env = run.repo, append(os.Environ(), "GOCACHE="+building, "GOMODCACHE="+goEnv.modules, "GOWORK=off", "GOFLAGS=")
		if output, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("go %s: %w: %s", args[0], err, tail(output))
		}
	}
	if err := os.Rename(building, r.warmCacheDir(job)); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

func (r *Runner) warmCacheDir(job Job) string {
	return filepath.Join(r.cfg.StateDir, "gocache", job.ID+"-"+job.BaseCommit[:12])
}

// freshCache gives the workspace its own copy of the job's warm build cache.
func (r *Runner) freshCache(job Job, run workspace) error {
	if err := os.RemoveAll(run.goCache); err != nil {
		return err
	}
	return os.CopyFS(run.goCache, os.DirFS(r.warmCacheDir(job)))
}

// keepChanges writes everything the attempt changed, committed or not, to a
// file. Git runs isolated here, because the attempt could write the
// repository's settings and those can name programs for Git to start.
func (r *Runner) keepChanges(ctx context.Context, job Job, run workspace) (*capture, error) {
	iso, env, err := r.jobIsolation(run)
	if err != nil {
		return nil, err
	}
	if stderr, _, err := iso.run(ctx, run.repo, env, "", io.Discard, "git", "add", "--all"); err != nil {
		return nil, fmt.Errorf("git add: %w: %s", err, tail(stderr))
	}
	dir := filepath.Join(r.cfg.StateDir, "patches")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(dir, job.ID+"-*.diff")
	if err != nil {
		return nil, err
	}
	patch := &capture{file: file, left: captureLimit}
	stderr, _, err := iso.run(ctx, run.repo, env, "", patch, "git", "diff", "--cached", "--binary", run.base)
	if err != nil {
		err = fmt.Errorf("git diff: %w: %s", err, tail(stderr))
	}
	return patch, errors.Join(err, file.Close())
}

func (r *Runner) applyReference(ctx context.Context, job Job, run workspace) error {
	patch := job.referencePatch(r.cfg.Dir)
	if job.ReferenceCommit != "" {
		diff, err := git(ctx, r.cfg.Repo, "diff", "--binary", job.BaseCommit, job.ReferenceCommit, "--", ".", ":(exclude)*_test.go")
		if err != nil {
			return err
		}
		patch = filepath.Join(run.temp, "reference.patch")
		if err := os.WriteFile(patch, []byte(diff), 0o600); err != nil {
			return err
		}
	}
	_, err := git(ctx, run.repo, "apply", patch)
	return err
}

// grade returns why the attempt does not solve the job, or "" when it does.
func (r *Runner) grade(ctx context.Context, job Job, run workspace) (string, error) {
	// The attempt may have left a link in place of a file or folder. A Root
	// refuses to follow one out of the workspace.
	root, err := os.OpenRoot(run.repo)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if job.Review != nil {
		return job.Review.grade(root)
	}
	if err := layHiddenTests(root, job.Tests.Packages, os.DirFS(job.hiddenFiles(r.cfg.Dir))); err != nil {
		return "", err
	}
	// The attempt may have left anything in its build cache.
	if err := r.freshCache(job, run); err != nil {
		return "", err
	}
	iso, env, err := r.jobIsolation(run)
	if err != nil {
		return "", err
	}
	limited, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()
	stderr, _, buildErr := iso.run(limited, run.repo, env, "", io.Discard, append([]string{"go", "build"}, job.Tests.Packages...)...)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if buildErr != nil {
		if !ran(buildErr) {
			return "", buildErr
		}
		return "does not build: " + tail(stderr), nil
	}
	stdout, err := tempCapture(captureLimit)
	if err != nil {
		return "", err
	}
	defer stdout.file.Close()
	argv := append([]string{"go", "test", "-json", "-count=1", "-vet=off"}, job.Tests.Packages...)
	stderr, _, testErr := iso.run(limited, run.repo, env, "", stdout, argv...)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if testErr != nil && !ran(testErr) {
		return "", testErr
	}
	return testVerdict(stdout.reader(), stderr, job.Tests.Names, testErr), nil
}

// ran reports whether the command behind err started and then failed, also by
// running out of time. That is the attempt's doing; not starting isn't.
func ran(err error) bool {
	exit, ok := errors.AsType[*exec.ExitError](err)
	return ok && exit != nil
}

// layHiddenTests replaces the test files of the packages under test with the
// hidden ones, so an attempt is judged on its code and not on tests it wrote,
// changed or broke.
func layHiddenTests(repo *os.Root, packages []string, hidden fs.FS) error {
	for _, pkg := range packages {
		files, err := fs.Glob(repo.FS(), path.Join(path.Clean(pkg), "*_test.go"))
		if err != nil {
			return err
		}
		for _, file := range files {
			if err := repo.Remove(file); err != nil {
				return err
			}
		}
	}
	return fs.WalkDir(hidden, ".", func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(hidden, file)
		if err != nil {
			return err
		}
		if err := repo.MkdirAll(path.Dir(file), 0o750); err != nil {
			return err
		}
		return repo.WriteFile(file, data, 0o600)
	})
}

// testVerdict reads `go test -json`: every named test must report a pass.
func testVerdict(stdout io.Reader, stderr []byte, names []string, testErr error) string {
	verdicts := make(map[string]string)
	var build, printed ending
	err := eachLine(stdout, func(line []byte) {
		fmt.Fprintf(&printed, "%s\n", line)
		var event struct{ Action, Test, Output string }
		if json.Unmarshal(line, &event) != nil {
			return
		}
		switch event.Action {
		case "build-output":
			fmt.Fprint(&build, event.Output)
		case "pass", "fail", "skip":
			// The name may be in two packages; a pass in one doesn't undo what
			// happened in the other.
			if verdict := verdicts[event.Test]; slices.Contains(names, event.Test) && (verdict == "" || verdict == "pass") {
				verdicts[event.Test] = event.Action
			}
		}
	})
	missed := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return verdicts[name] == "pass" })
	switch {
	case err != nil:
		return fmt.Sprintf("what the tests printed can't be graded: %v", err)
	case len(missed) > 0 && len(build.text) > 0:
		return "the hidden tests do not compile against the attempt: " + tail(build.text)
	case len(missed) > 0:
		return strings.TrimSpace("hidden tests failed: " + strings.Join(missed, ", ") + " " + tail(stderr))
	case testErr != nil:
		return "a hidden test failed: " + tail(printed.text)
	}
	return ""
}

type goEnvironment struct{ root, modules string }

// goPaths asks the installed Go where it is, away from any go.mod, which could
// have another version answer.
func goPaths(ctx context.Context) (goEnvironment, error) {
	cmd := exec.CommandContext(ctx, "go", "env", "GOROOT", "GOMODCACHE")
	cmd.Dir, cmd.Env = string(filepath.Separator), append(os.Environ(), "GOTOOLCHAIN=local", "GOWORK=off")
	output, err := cmd.Output()
	if err != nil {
		return goEnvironment{}, fmt.Errorf("go env: %w", err)
	}
	root, modules, _ := strings.Cut(strings.TrimSpace(string(output)), "\n")
	if root, err = realPath(root); err != nil {
		return goEnvironment{}, err
	}
	if modules, err = realPath(modules); err != nil {
		return goEnvironment{}, err
	}
	return goEnvironment{root, modules}, nil
}

// realPath resolves the symbolic links in a path that is named inside the
// sandbox, where a link that lies in a hidden folder is gone. After an error,
// and for a path that doesn't exist yet, it returns the path as it was.
func realPath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if errors.Is(err, fs.ErrNotExist) {
		return path, nil
	}
	if err != nil {
		return path, err
	}
	return resolved, nil
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, tail(stderr.Bytes()))
	}
	return stdout.String(), nil
}
