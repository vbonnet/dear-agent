package workflows_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const macOS = "macos-latest"

type macWorkflow struct {
	On   yaml.Node
	Jobs map[string]struct {
		RunsOn   string `yaml:"runs-on"`
		Strategy struct {
			Matrix struct{ OS, Exclude yaml.Node }
		}
	}
}

// Drafts must not take a Mac, and marking one ready must start the macOS tests.
// The required macOS check has to be missing on a draft: GitHub counts a skipped
// check as passed, so a skipped job would let a pull request merge untested.
func TestOnlyReadyPullRequestsUseMacs(t *testing.T) {
	paths, err := filepath.Glob("../../.github/workflows/*.yml")
	if err != nil {
		t.Fatal(err)
	}
	var macJobs []string
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var wf macWorkflow
		if err := yaml.Unmarshal(raw, &wf); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		var on map[string]yaml.Node
		if wf.On.Decode(&on) != nil {
			continue
		}
		pull, ok := on["pull_request"]
		if !ok {
			continue
		}
		for name, job := range wf.Jobs {
			id := filepath.Base(path) + "/" + name
			if strings.HasPrefix(job.RunsOn, "macos") {
				t.Errorf("%s runs on a Mac for drafts too", id)
			}
			matrix := job.Strategy.Matrix
			ready := matrixSystems(t, matrix.OS, matrix.Exclude, "false")
			if !slices.Contains(ready, macOS) {
				continue
			}
			macJobs = append(macJobs, id)
			if got := matrixSystems(t, matrix.OS, matrix.Exclude, "true"); !slices.Equal(got, []string{"ubuntu-latest"}) {
				t.Errorf("%s covers %v on a draft, want only Linux", id, got)
			}
			// Pushes, schedules and manual runs have no pull request.
			if got := matrixSystems(t, matrix.OS, matrix.Exclude, ""); !slices.Equal(got, ready) {
				t.Errorf("%s covers %v without a pull request, want %v", id, got, ready)
			}
			var filter struct{ Types []string }
			if err := pull.Decode(&filter); err != nil {
				t.Fatalf("%s: %v", id, err)
			}
			for _, event := range []string{"opened", "synchronize", "reopened", "ready_for_review"} {
				if !slices.Contains(filter.Types, event) {
					t.Errorf("%s doesn't start on %s", id, event)
				}
			}
		}
	}
	slices.Sort(macJobs)
	if want := []string{"ci.yml/build-and-test", "ci.yml/ci", "cross-platform-test.yml/unix"}; !slices.Equal(macJobs, want) {
		t.Errorf("jobs that cover macOS on a ready pull request: %v, want %v", macJobs, want)
	}
}

// matrixSystems returns the systems that GitHub makes jobs for when
// github.event.pull_request.draft has this value, which is empty when the event
// has no pull request.
func matrixSystems(t *testing.T, axis, exclude yaml.Node, draft string) []string {
	t.Helper()
	var systems []string
	decodeMatrix(t, axis, draft, &systems)
	var excluded []struct{ OS string }
	decodeMatrix(t, exclude, draft, &excluded)
	return slices.DeleteFunc(systems, func(system string) bool {
		return slices.ContainsFunc(excluded, func(entry struct{ OS string }) bool { return entry.OS == system })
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
