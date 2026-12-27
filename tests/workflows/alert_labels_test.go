// Package workflows_test holds repository-wide contracts for the GitHub
// workflow definitions that no single command owns.
package workflows_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	// A label argument is quoted, and can then hold spaces, or is a single word.
	labelFlagRe   = regexp.MustCompile(`(?:--label|-l)[ =]+(?:"([^"]+)"|'([^']+)'|([^\s"']+))`)
	labelCreateRe = regexp.MustCompile(`\bgh label create +(?:"([^"]+)"|'([^']+)'|([^\s"']+))`)
	issueCreateRe = regexp.MustCompile(`\bgh issue create\b`)
)

type workflowFile struct {
	Jobs map[string]struct {
		Steps []struct {
			Name string `yaml:"name"`
			ID   string `yaml:"id"`
			If   string `yaml:"if"`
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
					risky = append(risky, job+" / "+step.Name+": "+argument(m))
				}
			}
		}
	}
	return risky
}

// argument returns the one alternative of a quoted-or-bare group that matched.
func argument(match []string) string { return strings.Join(match[1:], "") }

// unlabelledAlerts returns "job / step: label" for every issue a workflow
// creates with a label the same job has not ensured beforehand. A create in an
// earlier step counts only when that step runs whenever the alert's step does:
// it has no condition, or the same one.
func unlabelledAlerts(t *testing.T, raw []byte) (missing []string, alerts int) {
	t.Helper()
	var wf workflowFile
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	for job, def := range wf.Jobs {
		ensured := map[string][]string{} // label to the conditions of the steps creating it
		for _, step := range def.Steps {
			for _, command := range shellCommands(step.Run) {
				if m := labelCreateRe.FindStringSubmatch(command); m != nil {
					ensured[argument(m)] = append(ensured[argument(m)], step.If)
				}
				if !issueCreateRe.MatchString(command) {
					continue
				}
				for _, m := range labelFlagRe.FindAllStringSubmatch(command, -1) {
					for label := range strings.SplitSeq(argument(m), ",") {
						label = strings.TrimSpace(label)
						alerts++
						if conditions := ensured[label]; !slices.Contains(conditions, "") && !slices.Contains(conditions, step.If) {
							missing = append(missing, job+" / "+step.Name+": "+label)
						}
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
		{"one of two labels created", "gh label create audit || true\ngh issue create --label \"audit,missing\"", 1},
		{"both labels created, one with a space", "gh label create audit || true\ngh label create \"help wanted\" || true\ngh issue create --label \"audit, help wanted\"", 0},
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

func TestLabelCreateMustRunWheneverTheAlertDoes(t *testing.T) {
	const create, alert = "gh label create audit || true", "gh issue create --label audit"
	tests := []struct {
		name              string
		createIf, alertIf string
		wantMissing       int
	}{
		{"both unconditional", "", "", 0},
		{"the alert alone is conditional", "", "env.count != '0'", 0},
		{"the same condition", "env.count != '0'", "env.count != '0'", 0},
		{"a create that never runs", "false", "", 1},
		{"a create for another event", "github.event_name == 'push'", "always()", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := yaml.Marshal(map[string]any{"jobs": map[string]any{"j": map[string]any{"steps": []map[string]string{
				{"name": "create", "if": tt.createIf, "run": create},
				{"name": "alert", "if": tt.alertIf, "run": alert},
			}}}})
			if err != nil {
				t.Fatal(err)
			}
			if missing, _ := unlabelledAlerts(t, raw); len(missing) != tt.wantMissing {
				t.Fatalf("missing = %v, want %d", missing, tt.wantMissing)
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
