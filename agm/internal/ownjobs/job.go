// Package ownjobs benchmarks models on jobs this repository has already done.
//
// A job is a merged pull request, replayed: the repository as it stood before
// the work, a description of what was wanted, and a check the model never
// sees. Runner gives one to a coding tool inside a sandbox that reaches
// nothing but the model's own API, then grades what the tool leaves behind.
package ownjobs

import (
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// Roles a job's result speaks for, as named in config/roles.yaml.
const (
	roleImplementer = "implementer"
	roleReviewer    = "reviewer"
)

// How a job went the first time.
const (
	outcomeFinished = "finished"
	outcomeFailed   = "failed"
)

// Job is one case file in evals/own-jobs/cases.
type Job struct {
	ID      string `yaml:"id"`
	Role    string `yaml:"role"`
	Outcome string `yaml:"outcome"`
	// Source names the pull requests the job comes from.
	Source string `yaml:"source"`
	// BaseCommit is the repository the model starts from.
	BaseCommit string `yaml:"base_commit"`
	// ReferenceCommit is a commit whose non-test changes, taken from
	// BaseCommit, solve the job. A job without one keeps a reference.patch
	// with its hidden files.
	ReferenceCommit string       `yaml:"reference_commit,omitempty"`
	Prompt          string       `yaml:"prompt"`
	Tests           *TestCheck   `yaml:"tests,omitempty"`
	Review          *ReviewCheck `yaml:"review,omitempty"`
}

// TestCheck solves a job when Packages build and every hidden test passes.
type TestCheck struct {
	// Packages are the ones the hidden tests belong to or depend on.
	Packages []string `yaml:"packages"`
	// Names are the hidden tests. Each must report a pass, so a run that ends
	// early counts as unsolved.
	Names []string `yaml:"names"`
}

// ReviewCheck solves a job when one of the first MaxFindings findings in
// review.json is a defect that is known to be there.
type ReviewCheck struct {
	MaxFindings int      `yaml:"max_findings"`
	Defects     []Defect `yaml:"defects"`
}

// Defect is something a later pull request had to repair.
type Defect struct {
	RepairedBy string   `yaml:"repaired_by"`
	Regions    []Region `yaml:"regions"`
	// Says holds patterns that the finding's text must all match, so that a
	// remark about the right line but another matter does not count.
	Says []string `yaml:"says"`
}

// Region is a range of lines in a file.
type Region struct {
	File string `yaml:"file"`
	From int    `yaml:"from"`
	To   int    `yaml:"to"`
}

var (
	jobIDPattern  = regexp.MustCompile(`^[a-z0-9-]+$`)
	commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// loadJobs reads every case file below dir.
func loadJobs(dir string) ([]Job, error) {
	files, err := filepath.Glob(filepath.Join(dir, "cases", "*.yaml"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no jobs in %s", filepath.Join(dir, "cases"))
	}
	jobs := make([]Job, 0, len(files))
	for _, file := range files {
		job, err := loadJob(file)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if err := job.validate(dir); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if job.ID != strings.TrimSuffix(filepath.Base(file), ".yaml") {
			return nil, fmt.Errorf("%s: id %q is not the file name", file, job.ID)
		}
		jobs = append(jobs, job)
	}
	return jobs, nil
}

func loadJob(name string) (Job, error) {
	var job Job
	file, err := os.Open(name)
	if err != nil {
		return job, err
	}
	defer file.Close()
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(&job); err != nil {
		return job, err
	}
	if err := decoder.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return job, errors.New("a case file holds one YAML document and nothing after it")
	}
	return job, nil
}

func (j Job) validate(dir string) error {
	switch {
	case !jobIDPattern.MatchString(j.ID):
		return fmt.Errorf("id = %q", j.ID)
	case !slices.Contains([]string{roleImplementer, roleReviewer}, j.Role):
		return fmt.Errorf("role = %q", j.Role)
	case !slices.Contains([]string{outcomeFinished, outcomeFailed}, j.Outcome):
		return fmt.Errorf("outcome = %q", j.Outcome)
	case strings.TrimSpace(j.Source) == "" || strings.TrimSpace(j.Prompt) == "":
		return errors.New("source and prompt are required")
	case !commitPattern.MatchString(j.BaseCommit):
		return fmt.Errorf("base_commit = %q, want a full commit id", j.BaseCommit)
	case (j.Role == roleReviewer) != (j.Review != nil), (j.Role == roleImplementer) != (j.Tests != nil):
		return fmt.Errorf("role = %s: an implementer's job has tests and a reviewer's a review, and neither has both", j.Role)
	}
	if err := j.validateReference(dir); err != nil {
		return err
	}
	if j.Review != nil {
		return j.Review.validate()
	}
	return j.validateTests(dir)
}

func (j Job) validateReference(dir string) error {
	_, err := os.Stat(j.referencePatch(dir))
	switch {
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return err
	case (err == nil) == (j.ReferenceCommit != ""):
		return errors.New("a job has either a reference_commit or a reference.patch")
	case j.ReferenceCommit != "" && !commitPattern.MatchString(j.ReferenceCommit):
		return fmt.Errorf("reference_commit = %q, want a full commit id", j.ReferenceCommit)
	}
	return nil
}

func (j Job) validateTests(dir string) error {
	if len(j.Tests.Packages) == 0 || len(j.Tests.Names) == 0 {
		return errors.New("tests need packages and names")
	}
	for _, pkg := range j.Tests.Packages {
		if pkg != "." && (!strings.HasPrefix(pkg, "./") || !fs.ValidPath(pkg[2:])) {
			return fmt.Errorf("package %q is not a folder of the repository, written as ./folder", pkg)
		}
	}
	var defined []string
	hidden := os.DirFS(j.hiddenFiles(dir))
	err := fs.WalkDir(hidden, ".", func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if !strings.HasSuffix(file, "_test.go") || !j.Tests.covers(path.Dir(file)) {
			return fmt.Errorf("%s is not a test file of a graded package", file)
		}
		names, err := testsIn(hidden, file)
		defined = append(defined, names...)
		return err
	})
	if err != nil {
		return fmt.Errorf("hidden tests: %w", err)
	}
	for _, name := range j.Tests.Names {
		first := slices.Index(defined, name)
		if first < 0 {
			return fmt.Errorf("hidden tests: none in %s is named %q", j.hiddenFiles(dir), name)
		}
		if slices.Contains(defined[first+1:], name) {
			return fmt.Errorf("hidden tests: %s is in more than one file, so its verdict would be unclear", name)
		}
	}
	return nil
}

// testsIn lists the tests in a file that Go would run on this system, by the
// rules of `go help testfunc` and `go help buildconstraint`. A name that is
// none of them can't pass, or, when it is empty, is how Go reports a package.
func testsIn(files fs.FS, name string) ([]string, error) {
	system := build.Default
	system.OpenFile = func(path string) (io.ReadCloser, error) { return files.Open(filepath.ToSlash(path)) }
	if included, err := system.MatchFile(filepath.Dir(name), filepath.Base(name)); err != nil || !included {
		return nil, err
	}
	data, err := fs.ReadFile(files, name)
	if err != nil {
		return nil, err
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), name, data, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var tests []string
	for _, declaration := range parsed.Decls {
		function, ok := declaration.(*ast.FuncDecl)
		if ok && function.Recv == nil && isTestName(function.Name.Name) {
			tests = append(tests, function.Name.Name)
		}
	}
	return tests, nil
}

func isTestName(name string) bool {
	suffix, ok := strings.CutPrefix(name, "Test")
	first, _ := utf8.DecodeRuneInString(suffix)
	return ok && !unicode.IsLower(first) && name != "TestMain"
}

// covers reports whether folder, relative to the repository, is one of the
// packages under test.
func (t TestCheck) covers(folder string) bool {
	return slices.ContainsFunc(t.Packages, func(pkg string) bool { return path.Clean(pkg) == path.Clean(folder) })
}

func (r ReviewCheck) validate() error {
	if r.MaxFindings < 1 || len(r.Defects) == 0 {
		return errors.New("a review needs max_findings and defects")
	}
	for _, defect := range r.Defects {
		if defect.RepairedBy == "" || len(defect.Regions) == 0 || len(defect.Says) == 0 || slices.Contains(defect.Says, "") {
			return errors.New("a defect needs repaired_by, regions and says")
		}
		for _, pattern := range defect.Says {
			if _, err := regexp.Compile(pattern); err != nil {
				return err
			}
		}
		for _, region := range defect.Regions {
			if !fs.ValidPath(region.File) || region.From < 1 || region.To < region.From {
				return fmt.Errorf("region = %+v, want lines of a file, written as folder/file.go from the root", region)
			}
		}
	}
	return nil
}

// hiddenFiles is laid over the workspace to grade a job. It sits below
// testdata so that Go tools leave the test files in it alone.
func (j Job) hiddenFiles(dir string) string { return filepath.Join(dir, "testdata", j.ID, "hidden") }

func (j Job) referencePatch(dir string) string {
	return filepath.Join(dir, "testdata", j.ID, "reference.patch")
}
