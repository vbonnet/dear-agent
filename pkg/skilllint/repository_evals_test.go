package skilllint_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// These tests check that the eval cases of this repository's own skills can be
// loaded. They never call a model. Running the evals does; see the README
// beside a skill's cases.

// skillsWithoutEvals are the skills that had no eval cases when this check was
// added. Take a name off when its skill gets some; never add one.
var skillsWithoutEvals = []string{"code-health-budget", "pr-merge-blockers", "split-prs"}

// evalCase is the part of case.yaml that these checks read.
type evalCase struct {
	SchemaVersion   string `yaml:"schema_version"`
	Name            string `yaml:"name"`
	ExpectedOutcome string `yaml:"expected_outcome"`
	Context         struct {
		ScaffoldScript string `yaml:"scaffold_script"`
	} `yaml:"context"`
}

var inputFilesRe = regexp.MustCompile(`(?m)^Input files: (.+)$`)

func TestEverySkillHasEvals(t *testing.T) {
	skills, err := filepath.Glob(filepath.Join(skillsDir, "*", "SKILL.md"))
	if err != nil || len(skills) == 0 {
		t.Fatalf("found no skills in %s (%v)", skillsDir, err)
	}
	for _, path := range skills {
		skill := filepath.Base(filepath.Dir(path))
		cases, err := filepath.Glob(filepath.Join(skillsDir, skill, "evals", "*", "case.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		switch known := slices.Contains(skillsWithoutEvals, skill); {
		case len(cases) == 0 && !known:
			t.Errorf("%s has no eval case under evals/", skill)
		case len(cases) > 0 && known:
			t.Errorf("%s has eval cases now: take it off skillsWithoutEvals", skill)
		}
	}
}

// A case that `claude plugin eval` can't load is reported only to whoever runs
// it next, which can be months later.
func TestEvalCasesAreComplete(t *testing.T) {
	dirs, err := filepath.Glob(filepath.Join(skillsDir, "*", "evals", "*"))
	if err != nil || len(dirs) == 0 {
		t.Fatalf("found no eval case in %s (%v)", skillsDir, err)
	}
	for _, dir := range dirs {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if !info.IsDir() { // The suite README lives next to the cases.
			continue
		}
		name := filepath.Base(dir)
		t.Run(name, func(t *testing.T) {
			var c evalCase
			if err := yaml.Unmarshal(read(t, dir, "case.yaml"), &c); err != nil {
				t.Fatal(err)
			}
			if c.SchemaVersion != "1.1" || c.Name != name {
				t.Errorf("case.yaml has schema_version %q and name %q, want 1.1 and %s", c.SchemaVersion, c.Name, name)
			}
			if strings.TrimSpace(c.ExpectedOutcome) == "" {
				t.Error("case.yaml doesn't say what a good result looks like")
			}
			_, body := settings(t, dir, "prompt.md")
			if body == "" {
				t.Fatal("prompt.md gives the agent no task")
			}
			if err := checkInputFiles(t, dir, body, c.Context.ScaffoldScript); err != nil {
				t.Error(err)
			}
			checkGraders(t, dir)
		})
	}
}

// checkInputFiles runs the script that fills the agent's folder, and checks that
// it puts every file there that the prompt names.
func checkInputFiles(t *testing.T, dir, prompt, script string) error {
	t.Helper()
	matches := inputFilesRe.FindAllStringSubmatch(prompt, -1)
	if len(matches) == 0 {
		return nil
	}
	if !filepath.IsLocal(script) {
		return fmt.Errorf("case.yaml needs a local scaffold script, got %q", script)
	}
	path, err := filepath.Abs(filepath.Join(dir, script))
	if err != nil {
		return fmt.Errorf("resolve scaffold script %q: %w", script, err)
	}
	work := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path)
	cmd.WaitDelay = time.Second
	cmd.Dir = work
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w\n%s", script, err, out)
	}
	var files []string
	for _, m := range matches {
		files = append(files, strings.Split(m[1], ",")...)
	}
	var problems []error
	for _, file := range files {
		file = strings.TrimSpace(file)
		if !filepath.IsLocal(file) {
			problems = append(problems, fmt.Errorf("input %q must be inside the case workspace", file))
			continue
		}
		input := filepath.Join(work, file)
		if strings.HasSuffix(file, "/") {
			entries, err := os.ReadDir(input)
			if err != nil {
				problems = append(problems, fmt.Errorf("%s must create input directory %s: %w", script, file, err))
			} else if len(entries) == 0 {
				problems = append(problems, fmt.Errorf("%s left input directory %s empty", script, file))
			}
			continue
		}
		if info, err := os.Stat(input); err != nil {
			problems = append(problems, fmt.Errorf("%s must place input file %s: %w", script, file, err))
		} else if !info.Mode().IsRegular() {
			problems = append(problems, fmt.Errorf("%s must place a regular file at %s", script, file))
		}
	}
	return errors.Join(problems...)
}

func checkGraders(t *testing.T, dir string) {
	t.Helper()
	graders, err := filepath.Glob(filepath.Join(dir, "graders", "*.md"))
	if err != nil || len(graders) == 0 {
		t.Fatalf("no graders (%v)", err)
	}
	for _, path := range graders {
		file := filepath.Base(path)
		front, body := settings(t, filepath.Dir(path), file)
		if front["type"] != "llm" {
			t.Errorf("%s has type %v, want llm", file, front["type"])
		}
		if body == "" {
			t.Errorf("%s checks nothing", file)
		}
	}
}

// settings splits a file into the YAML block it starts with and its text.
func settings(t *testing.T, dir, file string) (map[string]any, string) {
	t.Helper()
	parts := bytes.SplitN(read(t, dir, file), []byte("---\n"), 3)
	if len(parts) != 3 || len(parts[0]) != 0 {
		t.Fatalf("%s doesn't start with a settings block", file)
	}
	front := map[string]any{}
	if err := yaml.Unmarshal(parts[1], &front); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return front, strings.TrimSpace(string(parts[2]))
}

func read(t *testing.T, dir, file string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
