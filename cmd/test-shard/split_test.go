package main

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func fixture() []string {
	var packages []string
	for name := range slowPackages {
		packages = append(packages, modulePrefix+name)
	}
	for i := range 500 {
		packages = append(packages, fmt.Sprintf("%spkg/p%03d", modulePrefix, i))
	}
	return packages
}

func TestSplitPutsEveryPackageInExactlyOneShard(t *testing.T) {
	packages := fixture()
	for n := 1; n <= 5; n++ {
		seen := map[string]int{}
		for _, shard := range split(packages, n, 800) {
			for _, pkg := range shard {
				seen[pkg]++
			}
		}
		if len(seen) != len(packages) {
			t.Errorf("%d shards hold %d packages, want %d", n, len(seen), len(packages))
		}
		for pkg, count := range seen {
			if count != 1 {
				t.Errorf("%d shards: %s is in %d of them", n, pkg, count)
			}
		}
	}
}

// Two machines compute the split separately, so it must not depend on the
// order in which the packages arrive.
func TestSplitIgnoresInputOrder(t *testing.T) {
	packages := fixture()
	want := split(packages, 2, 800)
	for range 20 {
		rand.Shuffle(len(packages), func(i, j int) { packages[i], packages[j] = packages[j], packages[i] })
		if got := split(packages, 2, 800); !slices.EqualFunc(got, want, slices.Equal) {
			t.Fatal("the same packages in another order gave another split")
		}
	}
}

func TestSplitBalancesTheWork(t *testing.T) {
	const otherWork = 800
	loads := []int{0, otherWork}
	for i, shard := range split(fixture(), 2, otherWork) {
		for _, pkg := range shard {
			loads[i] += seconds(pkg)
		}
		if !slices.IsSortedFunc(shard, func(a, b string) int { return seconds(b) - seconds(a) }) {
			t.Errorf("shard %d doesn't start with its slowest packages", i+1)
		}
	}
	if diff := max(loads[0], loads[1]) - min(loads[0], loads[1]); diff > defaultSeconds {
		t.Errorf("loads %v differ by %d package seconds", loads, diff)
	}
}

func TestRunPrintsItsShard(t *testing.T) {
	list := func() ([]string, error) { return []string{"m/b", "m/a", "m/c"}, nil }
	var all []string
	for _, shard := range []string{"1", "2"} {
		var stdout, stderr bytes.Buffer
		if code := run([]string{"-shard", shard, "-of", "2"}, list, &stdout, &stderr); code != 0 {
			t.Fatalf("shard %s: exit %d: %s", shard, code, &stderr)
		}
		all = append(all, strings.Fields(stdout.String())...)
	}
	slices.Sort(all)
	if !slices.Equal(all, []string{"m/a", "m/b", "m/c"}) {
		t.Errorf("shards print %q", all)
	}
}

func TestRunRefusesWhatWouldTestNothing(t *testing.T) {
	one := func() ([]string, error) { return []string{"m/a"}, nil }
	for _, tc := range []struct {
		name string
		args []string
		list func() ([]string, error)
		want int
	}{
		{"no flags", nil, one, 2},
		{"shard zero", []string{"-shard", "0", "-of", "2"}, one, 2},
		{"shard past the end", []string{"-shard", "3", "-of", "2"}, one, 2},
		{"negative work", []string{"-shard", "1", "-of", "1", "-other-work", "-1"}, one, 2},
		{"extra argument", []string{"-shard", "1", "-of", "1", "./..."}, one, 2},
		{"empty shard", []string{"-shard", "2", "-of", "2"}, one, 1},
		{"go list failed", []string{"-shard", "1", "-of", "1"}, func() ([]string, error) { return nil, errors.New("no module") }, 1},
	} {
		var stdout, stderr bytes.Buffer
		if got := run(tc.args, tc.list, &stdout, &stderr); got != tc.want {
			t.Errorf("%s: exit %d, want %d", tc.name, got, tc.want)
		}
		if stdout.Len() > 0 || stderr.Len() == 0 {
			t.Errorf("%s: stdout %q, stderr %q", tc.name, &stdout, &stderr)
		}
	}
}

// A renamed package would silently fall back to the default weight.
func TestSlowPackagesExist(t *testing.T) {
	for name := range slowPackages {
		if info, err := os.Stat("../../" + name); err != nil || !info.IsDir() {
			t.Errorf("slowPackages names %s, which is not a directory", name)
		}
	}
}

type workflowStep struct {
	Name, Run, Uses, If string
	With, Env           map[string]string
}

// setup-go's cache belongs to the first job that finishes, and a cache saved by
// a pull request is invisible to every other one.
func TestWorkflowKeepsAGoCachePerShard(t *testing.T) {
	raw, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct{ Steps []workflowStep }
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	steps := map[string]workflowStep{}
	for _, step := range wf.Jobs["ci"].Steps {
		action, _, _ := strings.Cut(step.Uses, "@")
		steps[action] = step
	}
	restore, save := steps["actions/cache/restore"], steps["actions/cache/save"]
	if steps["actions/setup-go"].With["cache"] != "false" {
		t.Error("setup-go must not restore its shared cache over the shard's own")
	}
	if restore.With["path"] == "" || restore.With["path"] != save.With["path"] {
		t.Errorf("restored paths %q and saved paths %q must be the same, or GitHub never matches the cache", restore.With["path"], save.With["path"])
	}
	if !strings.Contains(save.If, "github.event_name != 'pull_request'") {
		t.Errorf("a pull request must not save the cache, but the condition is %q", save.If)
	}
	var name workflowStep
	for _, step := range wf.Jobs["ci"].Steps {
		if strings.Contains(step.Run, "prefix=%s") {
			name = step
		}
	}
	integration := map[string]workflowStep{}
	for _, step := range wf.Jobs["integration-tests"].Steps {
		action, _, _ := strings.Cut(step.Uses, "@")
		integration[action] = step
	}
	if got := integration["actions/setup-go"].With["cache"]; got != "false" {
		t.Errorf("the integration job's setup-go has cache %q, want false", got)
	}
	if got := integration["actions/cache/restore"].With; got["path"] != save.With["path"] || !strings.HasPrefix(got["key"], "go-tests-ubuntu-latest-1-") {
		t.Errorf("the integration job restores %q from key %q, but the first Linux shard saves %q", got["path"], got["key"], save.With["path"])
	}
	for _, axis := range []string{"matrix.os", "matrix.shard"} {
		if !strings.Contains(name.Env["PREFIX"], axis) {
			t.Errorf("the cache name %q doesn't hold %s", name.Env["PREFIX"], axis)
		}
	}
	output := filepath.Join(t.TempDir(), "output")
	cmd := exec.Command("bash", "-e", "-c", name.Run)
	cmd.Env = append(os.Environ(), "PREFIX=go-tests-linux-1-", "SUMS=abc", "GITHUB_RUN_ID=9", "GITHUB_RUN_ATTEMPT=2", "GITHUB_OUTPUT="+output)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("naming the cache: %v: %s", err, out)
	}
	if got, err := os.ReadFile(output); err != nil || string(got) != "prefix=go-tests-linux-1-\nsums=abc\nkey=go-tests-linux-1-abc-9-2\n" {
		t.Errorf("the naming step wrote %q (%v)", got, err)
	}
	const key = "${{ steps.go-cache-name.outputs.key }}"
	if restore.With["key"] != key || save.With["key"] != key {
		t.Errorf("restore uses key %q and save uses %q, want %s", restore.With["key"], save.With["key"], key)
	}
	// Restoring first would let the saved cache grow from day to day.
	if restore.If != "github.event_name != 'schedule'" {
		t.Errorf("the daily run must start without a cache, but the condition is %q", restore.If)
	}
}

// The workflow writes the number of shards three times: in the matrix, in the
// -of flag and in the check name. A matrix that is one short would leave a
// whole shard untested with every check green.
func TestWorkflowRunsEveryShardOnce(t *testing.T) {
	raw, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Name, If string
			Strategy struct {
				Matrix struct {
					OS    yaml.Node            `yaml:"os"`
					Shard []int                `yaml:"shard"`
					Other map[string]yaml.Node `yaml:",inline"`
				}
			}
			Steps []workflowStep
		}
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	job := wf.Jobs["ci"]
	run := ""
	for _, step := range job.Steps {
		if step.Name == "Test" {
			run = step.Run
		}
	}
	match := regexp.MustCompile(`-shard \$\{\{ matrix\.shard \}\} -of (\d+) `).FindStringSubmatch(run)
	if match == nil {
		t.Fatalf("the Test step doesn't pass matrix.shard and -of to test-shard: %q", run)
	}
	of, err := strconv.Atoi(match[1])
	if err != nil {
		t.Fatal(err)
	}
	shards := slices.Clone(job.Strategy.Matrix.Shard)
	slices.Sort(shards)
	want := make([]int, of)
	for i := range want {
		want[i] = i + 1
	}
	if !slices.Equal(shards, want) {
		t.Errorf("matrix.shard is %v, want %v for -of %d", shards, want, of)
	}
	// The split leaves time for these on the last shard, so they must run there
	// and nowhere else.
	conditions := map[string]string{}
	for _, step := range job.Steps {
		conditions[step.Name] = step.If
	}
	for _, name := range []string{"Build", "Vet", "Validate tracked AI skills", "Verify AGM plugin hashes", "Lint"} {
		if got, want := conditions[name], fmt.Sprintf("matrix.shard == %d", of); got != want {
			t.Errorf("step %q runs if %q, want %q", name, got, want)
		}
	}
	if suffix := fmt.Sprintf(" of %d)", of); !strings.HasSuffix(job.Name, suffix) {
		t.Errorf("job name %q doesn't end in %q", job.Name, suffix)
	}
	// An include entry for a system that os leaves out would add a job for it,
	// without a shard.
	if len(job.Strategy.Matrix.Other) != 0 {
		t.Errorf("the matrix also has %v; only os and shard may be in it", slices.Collect(maps.Keys(job.Strategy.Matrix.Other)))
	}
	// tested-on-pr is skipped on a pull request, so its answer is empty there.
	// Then a draft runs on Linux, and everything else on both systems.
	if got, want := job.Strategy.Matrix.OS.Value, `${{ fromJSON(needs.tested-on-pr.outputs.systems || needs.still-draft.outputs.draft == 'true' && '["ubuntu-latest"]' || '["ubuntu-latest","macos-latest"]') }}`; got != want {
		t.Errorf("the shards run on %q, want %q", got, want)
	}
	if got, want := wf.Jobs["tested-on-pr"].If, "github.event_name == 'push' && github.ref == 'refs/heads/main'"; got != want {
		t.Errorf("tested-on-pr runs if %q, want %q", got, want)
	}
	var reported []string
	reporting := wf.Jobs["build-and-test"].Strategy.Matrix.OS
	if err := reporting.Decode(&reported); err != nil || !slices.Equal(reported, []string{"ubuntu-latest", "macos-latest"}) {
		t.Errorf("both required contexts must be reported, got %q (%v)", reported, err)
	}
	for outcome, pass := range map[string]bool{
		"success/success/true":    true,
		"success/failure/":        true, // a failed detector runs every shard
		"skipped/success/false":   true,
		"skipped/success/true":    false,
		"skipped/failure/":        false,
		"skipped/success/":        false,
		"failure/success/true":    false,
		"cancelled/success/true":  false,
		"skipped/cancelled/false": false,
		"//":                      false,
	} {
		cmd := exec.Command("bash", "-e", "-c", wf.Jobs["build-and-test"].Steps[0].Run)
		cmd.Env = append(os.Environ(), "OUTCOME="+outcome)
		if out, err := cmd.CombinedOutput(); (err == nil) != pass {
			t.Errorf("outcome %q: passed=%v, want %v: %s", outcome, err == nil, pass, out)
		}
	}
}
