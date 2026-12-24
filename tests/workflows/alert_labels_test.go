// Package workflows_test holds repository-wide contracts for the GitHub
// workflow definitions that no single command owns.
package workflows_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// `gh issue create --label X` fails when X does not exist in the repository,
// and it fails without filing anything. From 2026-08-21 to 2026-12-23 the
// stale-branch, dependency-freshness, monthly and CI-health monitors all found
// real problems and then died on that call, so none of them was ever reported.
// The label is state outside this repository, so no other check can see it.

var (
	labelFlagRe   = regexp.MustCompile(`(?:--label|-l)[ =]+["']?([A-Za-z0-9][A-Za-z0-9:_.-]*)`)
	labelCreateRe = regexp.MustCompile(`\bgh label create +["']?([A-Za-z0-9][A-Za-z0-9:_.-]*)`)
	issueCreateRe = regexp.MustCompile(`\bgh issue create\b`)
)

type workflowFile struct {
	Jobs map[string]struct {
		Steps []struct {
			Name string `yaml:"name"`
			Run  string `yaml:"run"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

// riskyLabelCreates returns every label creation that could do harm on its way to
// an alert: one that can stop the step, so the alert is lost to a label problem,
// or one that rewrites the color and description of a label people already use.
func riskyLabelCreates(t *testing.T, raw []byte) (risky []string) {
	t.Helper()
	var wf workflowFile
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	for job, def := range wf.Jobs {
		for _, step := range def.Steps {
			for _, command := range shellCommands(step.Run) {
				m := labelCreateRe.FindStringSubmatch(command)
				if m == nil {
					continue
				}
				if strings.Contains(command, "--force") || !strings.HasSuffix(command, "|| true") {
					risky = append(risky, job+" / "+step.Name+": "+m[1])
				}
			}
		}
	}
	return risky
}

// unlabelledAlerts returns "job / step: label" for every issue a workflow
// creates with a label the same job has not ensured beforehand.
func unlabelledAlerts(t *testing.T, raw []byte) (missing []string, alerts int) {
	t.Helper()
	var wf workflowFile
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	for job, def := range wf.Jobs {
		ensured := map[string]bool{}
		for _, step := range def.Steps {
			for _, command := range shellCommands(step.Run) {
				if m := labelCreateRe.FindStringSubmatch(command); m != nil {
					ensured[m[1]] = true
				}
				if !issueCreateRe.MatchString(command) {
					continue
				}
				for _, m := range labelFlagRe.FindAllStringSubmatch(command, -1) {
					alerts++
					if !ensured[m[1]] {
						missing = append(missing, job+" / "+step.Name+": "+m[1])
					}
				}
			}
		}
	}
	return missing, alerts
}

// shellCommands splits a run block into logical lines, joining backslash
// continuations so a flag on its own line stays with its command.
func shellCommands(run string) []string {
	var commands []string
	for line := range strings.SplitSeq(strings.ReplaceAll(run, "\\\n", " "), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			commands = append(commands, line)
		}
	}
	return commands
}

func TestAlertWorkflowsEnsureTheirLabels(t *testing.T) {
	dir := filepath.Join("..", "..", ".github", "workflows")
	paths, err := filepath.Glob(filepath.Join(dir, "*.yml"))
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		missing, alerts := unlabelledAlerts(t, raw)
		total += alerts
		for _, r := range riskyLabelCreates(t, raw) {
			t.Errorf("%s: %s must be created without --force and end in `|| true`, so it neither rewrites an existing label nor stops the alert",
				filepath.Base(path), r)
		}
		for _, m := range missing {
			t.Errorf("%s: %s is never created, so this alert cannot be filed where the label is missing; run `gh label create` for it earlier in the job",
				filepath.Base(path), m)
		}
	}
	// A parser that silently matches nothing would pass forever.
	if total == 0 {
		t.Fatal("found no labelled `gh issue create` in any workflow; the scan is broken")
	}
}

func TestUnlabelledAlertsDetection(t *testing.T) {
	tests := []struct {
		name string
		run  string
		want int
	}{
		{"label never created", "gh issue create --title x --label audit", 1},
		{"label created first", "gh label create audit || true\ngh issue create --label audit", 0},
		{"label created too late", "gh issue create --label audit\ngh label create audit || true", 1},
		{"a different label created", "gh label create other || true\ngh issue create --label audit", 1},
		{"flag on a continuation line", "gh issue create --title x \\\n  --label \"audit\"", 1},
		{"commented-out create does not count", "# gh label create audit\ngh issue create --label audit", 1},
		{"listing by label needs no label", "gh issue list --label audit", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var b strings.Builder
			b.WriteString("jobs:\n  j:\n    steps:\n      - name: s\n        run: |\n")
			for line := range strings.SplitSeq(tt.run, "\n") {
				b.WriteString("          " + line + "\n")
			}
			missing, _ := unlabelledAlerts(t, []byte(b.String()))
			if len(missing) != tt.want {
				t.Fatalf("missing = %v, want %d", missing, tt.want)
			}
		})
	}
}

func TestRiskyLabelCreatesDetection(t *testing.T) {
	tests := []struct {
		run  string
		want int
	}{
		{"gh label create audit --color fbca04 2>/dev/null || true", 0},
		{"gh label create audit \\\n            --color fbca04 2>/dev/null || true", 0},
		{"gh label create audit --color fbca04", 1},
		{"gh label create audit --force || true", 1},
	}
	for _, tt := range tests {
		raw := "jobs:\n  j:\n    steps:\n      - name: s\n        run: |\n          " + tt.run + "\n"
		if got := riskyLabelCreates(t, []byte(raw)); len(got) != tt.want {
			t.Errorf("%q: risky = %v, want %d", tt.run, got, tt.want)
		}
	}
}
