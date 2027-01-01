package workflows_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Drafts must not take a Mac, and marking one ready must start the macOS tests.
// The required macOS check has to be missing on a draft: GitHub counts a skipped
// check as passed, so a skipped job would let a pull request merge untested.
func TestOnlyReadyPullRequestsUseMacs(t *testing.T) {
	paths, err := filepath.Glob("../../.github/workflows/*.y*ml")
	if err != nil {
		t.Fatal(err)
	}
	var macJobs []string
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		jobs, problems := checkMacJobs(t, raw)
		for _, problem := range problems {
			t.Errorf("%s: %s", filepath.Base(path), problem)
		}
		for _, job := range jobs {
			macJobs = append(macJobs, filepath.Base(path)+"/"+job)
		}
	}
	slices.Sort(macJobs)
	if want := []string{"ci.yml/build-and-test", "ci.yml/ci", "cross-platform-test.yml/unix"}; !slices.Equal(macJobs, want) {
		t.Errorf("jobs that cover macOS on a ready pull request: %v, want %v", macJobs, want)
	}
}

// A workflow that the check can't read would pass it with a Mac on every draft.
func TestMacCheckReadsEveryKindOfWorkflow(t *testing.T) {
	const (
		ready  = "on: {pull_request: {types: [opened, synchronize, reopened, ready_for_review]}}\n"
		plain  = "jobs: {j: {runs-on: macos-latest}}"
		matrix = "jobs: {j: {runs-on: '${{ matrix.os }}', strategy: {matrix: {os: [ubuntu-latest, macos-latest]%s}}}}"
	)
	waits := strings.Replace(matrix, "%s", `, exclude: "${{ fromJSON(github.event.pull_request.draft && '[{\"os\":\"macos-latest\"}]' || '[]') }}"`, 1)
	always := strings.Replace(matrix, "%s", "", 1)
	for name, tc := range map[string]struct {
		workflow string
		ok       bool
	}{
		"one event":                     {"on: pull_request\n" + plain, false},
		"one event, matrix":             {"on: pull_request\n" + always, false},
		"one event, draft left out":     {"on: pull_request\n" + waits, false}, // nothing starts it when the draft is ready
		"list of events":                {"on: [push, pull_request]\n" + always, false},
		"list of events, one Mac":       {"on: [push, pull_request]\n" + plain, false},
		"event without settings":        {"on: {push: , pull_request: }\n" + always, false},
		"all types, draft not left out": {ready + always, false},
		"all types, one Mac":            {ready + plain, false},
		"pull_request_target":           {"on: pull_request_target\n" + always, false},
		"Mac added by include":          {ready + strings.Replace(matrix, "ubuntu-latest, macos-latest]%s", "ubuntu-latest], include: [{os: macos-latest}]", 1), false},
		"self-hosted Mac":               {ready + "jobs: {j: {runs-on: [self-hosted, macOS]}}", false},
		"Mac with a version":            {ready + strings.ReplaceAll(always, "macos-latest", "macos-15"), false},
		"only one shard left out":       {ready + strings.Replace(strings.Replace(waits, "{os: [", "{shard: [1, 2], os: [", 1), `\"}]`, `\", \"shard\": 1}]`, 1), false},
		"runner from elsewhere":         {ready + "jobs: {j: {runs-on: '${{ needs.pick.outputs.runner }}'}}", false},
		"runner from an anchor":         {ready + "env: {RUNNER: &mac macos-latest}\njobs: {j: {runs-on: *mac}}", false},
		"Mac for a reusable workflow":   {ready + "jobs: {j: {uses: ./.github/workflows/go-ci-reusable.yml, with: {os: macos-latest}}}", false},
		"no events":                     {plain, false},
		"draft left out":                {ready + waits, true},
		"draft left out, version":       {ready + strings.ReplaceAll(waits, "macos-latest", "macos-15"), true},
		"draft keeps Windows":           {ready + strings.Replace(waits, "[ubuntu-latest,", "[ubuntu-latest, windows-latest,", 1), true},
		"no pull request":               {"on: [push, schedule]\n" + plain, true},
		"no Mac":                        {"on: pull_request\njobs: {j: {runs-on: ubuntu-latest}}", true},
	} {
		t.Run(name, func(t *testing.T) {
			if _, problems := checkMacJobs(t, []byte(tc.workflow)); (len(problems) == 0) != tc.ok {
				t.Errorf("accepted=%v, want %v: %q", len(problems) == 0, tc.ok, problems)
			}
		})
	}
}

type macJob struct {
	RunsOn   any `yaml:"runs-on"`
	With     any
	Strategy struct {
		Matrix struct {
			OS, Exclude yaml.Node
			Other       map[string]any `yaml:",inline"`
		}
	}
}

// checkMacJobs returns the jobs that cover macOS for a ready pull request, and
// what is wrong with this workflow's use of Macs.
func checkMacJobs(t *testing.T, raw []byte) (jobs, problems []string) {
	t.Helper()
	var wf struct {
		On   yaml.Node
		Jobs map[string]macJob
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	on, err := eventFilters(wf.On)
	if err != nil {
		return nil, []string{err.Error()}
	}
	for _, event := range []string{"pull_request", "pull_request_target"} {
		filter, ok := on[event]
		if !ok {
			continue
		}
		for name, job := range wf.Jobs {
			matrix := job.Strategy.Matrix
			if isMac(job.RunsOn) || isMac(job.With) || isMac(matrix.Other) || isUnreadable(job.RunsOn) || isUnreadable(matrix.Other) {
				problems = append(problems, name+" can get a Mac without matrix.os, so drafts can too")
				continue
			}
			ready := matrixSystems(t, matrix.OS, matrix.Exclude, "false")
			others := slices.DeleteFunc(slices.Clone(ready), func(system string) bool { return isMac(system) })
			if slices.Equal(others, ready) {
				continue
			}
			jobs = append(jobs, name)
			if got := matrixSystems(t, matrix.OS, matrix.Exclude, "true"); !slices.Equal(got, others) {
				problems = append(problems, fmt.Sprintf("%s covers %v on a draft, want %v", name, got, others))
			}
			// Pushes, schedules and manual runs have no pull request.
			if got := matrixSystems(t, matrix.OS, matrix.Exclude, ""); !slices.Equal(got, ready) {
				problems = append(problems, fmt.Sprintf("%s covers %v without a pull request, want %v", name, got, ready))
			}
			for _, kind := range []string{"opened", "synchronize", "reopened", "ready_for_review"} {
				if !slices.Contains(filter.Types, kind) {
					problems = append(problems, fmt.Sprintf("%s doesn't start on %s", name, kind))
				}
			}
		}
	}
	return jobs, problems
}

type eventFilter struct{ Types []string }

// eventFilters reads `on`, which is one event, a list of them, or a map with
// their settings. An event without types gets GitHub's default ones.
func eventFilters(on yaml.Node) (map[string]eventFilter, error) {
	filters := map[string]eventFilter{}
	switch on.Kind {
	case yaml.ScalarNode:
		filters[on.Value] = eventFilter{}
	case yaml.SequenceNode:
		for _, event := range on.Content {
			filters[event.Value] = eventFilter{}
		}
	case yaml.MappingNode:
		var settings map[string]yaml.Node
		if err := on.Decode(&settings); err != nil {
			return nil, fmt.Errorf("read the events: %w", err)
		}
		for event, node := range settings {
			var filter eventFilter
			// A schedule is a list of times and has no types.
			if node.Kind == yaml.MappingNode {
				if err := node.Decode(&filter); err != nil {
					return nil, fmt.Errorf("read %s: %w", event, err)
				}
			}
			filters[event] = filter
		}
	default:
		return nil, errors.New("the workflow has no events that this test can read")
	}
	for event, filter := range filters {
		if filter.Types == nil {
			filters[event] = eventFilter{Types: []string{"opened", "synchronize", "reopened"}}
		}
	}
	return filters, nil
}

// isMac reports whether a runner label, or any label in a setting, is a Mac's.
func isMac(value any) bool {
	return strings.Contains(strings.ToLower(fmt.Sprint(value)), "macos")
}

// isUnreadable reports whether a setting takes its value from outside the matrix.
func isUnreadable(value any) bool {
	text := fmt.Sprint(value)
	return strings.Contains(text, "${{") && !strings.Contains(text, "matrix.")
}

// matrixSystems returns the systems that GitHub makes jobs for when
// github.event.pull_request.draft has this value, which is empty when the event
// has no pull request.
func matrixSystems(t *testing.T, axis, exclude yaml.Node, draft string) []string {
	t.Helper()
	var systems []string
	decodeMatrix(t, axis, draft, &systems)
	var excluded []map[string]any
	decodeMatrix(t, exclude, draft, &excluded)
	return slices.DeleteFunc(systems, func(system string) bool {
		// An entry that also names a shard leaves the other shards in.
		return slices.ContainsFunc(excluded, func(entry map[string]any) bool { return len(entry) == 1 && entry["os"] == system })
	})
}

// decodeMatrix reads a matrix value that is a list, or an expression that makes
// one: fromJSON around lookups and quoted strings joined by && and ||.
func decodeMatrix(t *testing.T, node yaml.Node, draft string, into any) {
	t.Helper()
	if node.Kind != yaml.ScalarNode {
		if err := node.Decode(into); node.Kind != 0 && err != nil {
			t.Fatal(err)
		}
		return
	}
	expression, ok := strings.CutPrefix(node.Value, "${{ fromJSON(")
	expression, closed := strings.CutSuffix(expression, ") }}")
	if !ok || !closed {
		t.Fatalf("unsupported matrix expression %q", node.Value)
	}
	values := map[string]string{
		"github.event.pull_request.draft": draft,
		// This job is skipped on a pull request. On a push it answers for itself.
		"needs.tested-on-pr.outputs.systems": "",
	}
	truthy := func(value string) bool { return value != "" && value != "false" }
	var result string
	for alternative := range strings.SplitSeq(expression, "||") {
		for term := range strings.SplitSeq(alternative, "&&") {
			term = strings.TrimSpace(term)
			if quoted, isString := strings.CutPrefix(term, "'"); isString {
				result = strings.TrimSuffix(quoted, "'")
			} else if value, known := values[term]; known {
				result = value
			} else {
				t.Fatalf("unsupported term %q in %q", term, node.Value)
			}
			if !truthy(result) {
				break
			}
		}
		if truthy(result) {
			break
		}
	}
	if err := json.Unmarshal([]byte(result), into); err != nil {
		t.Fatalf("%q gives %q: %v", node.Value, result, err)
	}
}
