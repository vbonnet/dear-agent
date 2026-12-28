package workflows_test

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Exercise the filters and concurrency keys in the workflow GitHub runs.
func TestCrossPlatformScheduling(t *testing.T) {
	raw, err := os.ReadFile("../../.github/workflows/cross-platform-test.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		On          map[string]yaml.Node `yaml:"on"`
		Concurrency struct {
			Group  string
			Cancel bool `yaml:"cancel-in-progress"`
		}
		Permissions map[string]string
		Jobs        map[string]map[string]yaml.Node
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	if !wf.Concurrency.Cancel {
		t.Error("a superseded PR run should be canceled")
	}
	if len(wf.Permissions) != 1 || wf.Permissions["contents"] != "read" {
		t.Errorf("unexpected permissions: %v", wf.Permissions)
	}
	checkCleanInstallTriggers(t, wf.On)

	// A shared job-level lock can still cancel checks in unrelated runs.
	for name, job := range wf.Jobs {
		if _, ok := job["concurrency"]; ok {
			t.Errorf("job %s adds a second concurrency policy", name)
		}
	}

	group := func(event, number, run string) string {
		values := map[string]string{"github.event_name": event, "github.event.pull_request.number": number, "github.run_id": run}
		return renderConcurrencyKey(t, wf.Concurrency.Group, values)
	}
	pr := group("pull_request", "1345", "52058586642")
	update := group("pull_request", "1345", "52059200000")
	if pr != update {
		t.Errorf("an update must supersede the previous PR run: %q vs %q", pr, update)
	}

	// PR numbers and run IDs are different namespaces. Reuse the numbers
	// deliberately so dropping the event name creates a visible collision.
	seen := map[string]string{}
	for _, tc := range []struct{ event, key string }{
		{"PR #1345", pr},
		{"PR #1697", group("pull_request", "1697", "52059107834")},
		{"weekly", group("schedule", "", "1345")},
		{"next week", group("schedule", "", "52059200004")},
		{"manual", group("workflow_dispatch", "", "1697")},
		{"second manual", group("workflow_dispatch", "", "52059200003")},
	} {
		key := strings.ToLower(tc.key)
		if strings.TrimSpace(key) == "" {
			t.Fatalf("%s has no concurrency group", tc.event)
		}
		if previous, exists := seen[key]; exists {
			t.Errorf("%s cancels %s in group %q", tc.event, previous, key)
		}
		seen[key] = tc.event
	}
}

var concurrencyExpr = regexp.MustCompile(`\$\{\{([^{}]+)\}\}`)

// Evaluate the context lookups and nonempty fallbacks used by this workflow.
// Reject unknown syntax instead of treating it as a literal key.
func renderConcurrencyKey(t *testing.T, pattern string, values map[string]string) string {
	t.Helper()
	key := concurrencyExpr.ReplaceAllStringFunc(pattern, func(token string) string {
		var selected string
		for term := range strings.SplitSeq(token[3:len(token)-2], "||") {
			value, known := values[strings.TrimSpace(term)]
			if !known {
				t.Fatalf("unsupported concurrency context %q", term)
			}
			if selected == "" {
				selected = value
			}
		}
		return selected
	})
	if strings.Contains(key, "${{") || strings.Contains(key, "}}") {
		t.Fatalf("malformed concurrency group %q", pattern)
	}
	return key
}

func checkCleanInstallTriggers(t *testing.T, on map[string]yaml.Node) {
	t.Helper()
	if len(on) != 3 {
		t.Errorf("expected only pull_request, schedule and workflow_dispatch, got %d triggers", len(on))
	}
	var pr map[string][]string
	pull, ok := on["pull_request"]
	if !ok {
		t.Fatal("pull_request missing")
	}
	if err := pull.Decode(&pr); err != nil {
		t.Fatal(err)
	}
	for _, filter := range []string{"branches", "paths"} {
		if _, ignored := pr[filter+"-ignore"]; ignored || slices.ContainsFunc(pr[filter], func(s string) bool { return strings.HasPrefix(s, "!") }) {
			t.Errorf("%s filter excludes eligible pull requests", filter)
		}
	}
	for _, branch := range []string{"main", "develop"} {
		if !slices.Contains(pr["branches"], branch) {
			t.Errorf("missing PR target %s", branch)
		}
	}
	for _, path := range []string{"engram/**", "pkg/benchmarks/**", "cmd/log-rotate/**", "internal/logrotate/**", ".github/workflows/cross-platform-test.yml"} {
		if !slices.Contains(pr["paths"], path) {
			t.Errorf("missing PR path %s", path)
		}
	}
	// GitHub uses these three activities when types is omitted.
	if types, explicit := pr["types"]; explicit {
		for _, kind := range []string{"opened", "reopened", "synchronize"} {
			if !slices.Contains(types, kind) {
				t.Errorf("pull_request.%s does not trigger clean installs", kind)
			}
		}
	}
	var schedule []struct{ Cron string }
	weekly := on["schedule"]
	if err := weekly.Decode(&schedule); err != nil || len(schedule) != 1 || schedule[0].Cron != "0 6 * * 0" {
		t.Errorf("expected weekly Sunday 06:00 UTC schedule, got %v (%v)", schedule, err)
	}
	if _, ok := on["workflow_dispatch"]; !ok {
		t.Error("manual dispatch missing")
	}
}
