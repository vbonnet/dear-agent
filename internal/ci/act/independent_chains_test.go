package act_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vbonnet/dear-agent/internal/ci"
	"github.com/vbonnet/dear-agent/internal/ci/act"
)

// Two independent failures must not share the first root's diagnostic.
// This contract also runs on builders without act or Docker.
func TestWorkflowDependencyReasons(t *testing.T) {
	dir := t.TempDir()
	executor := act.NewActExecutorWithPath(filepath.Join(dir, "missing-act"), dir)
	workflows := []string{"a", "b", "first", "second", "last"}
	deps := map[string][]string{"first": {"a"}, "second": {"b"}, "last": {"second"}}
	result, err := executor.ExecuteWorkflowsWithDependencies(t.Context(), ci.PipelineRequest{
		EventType: ci.EventPush, WorkingDir: dir,
	}, workflows, deps)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.OverallSuccess)
	require.Len(t, result.Results, len(workflows))
	for _, root := range []string{"a", "b"} {
		r := result.Results[root]
		require.NotNil(t, r)
		require.Error(t, r.Error)
		require.False(t, r.Skipped)
	}
	for child, parents := range deps {
		r := result.Results[child]
		require.NotNil(t, r)
		require.True(t, r.Skipped, child)
		require.Contains(t, r.SkipReason, "dependency "+parents[0]+" ", child)
		require.Nil(t, r.Result)
	}
}

// Exercise real, local shell steps. A failing root must not block the
// other branch of the graph, even two levels downstream.
func TestIndependentWorkflowChains(t *testing.T) {
	binary, err := exec.LookPath("act")
	if err != nil {
		t.Skip("requires act for the offline workflow exercise")
	}
	dir := t.TempDir()
	home := t.TempDir()
	conf := filepath.Join(home, ".config")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", conf)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(dir, "unused.sock"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	require.NoError(t, os.MkdirAll(filepath.Join(conf, "act"), 0700))
	config := []byte("--platform=offline=-self-hosted\n--pull=false\n--action-offline-mode\n--no-cache-server\n")
	require.NoError(t, os.WriteFile(filepath.Join(conf, "act", "actrc"), config, 0600))
	executor := act.NewActExecutorWithPath(binary, "")
	workflows := []string{"bad.yml", "good.yml", "blocked.yml", "ok.yml", "last.yml", "done.yml", "join.yml"}
	deps := map[string][]string{
		"blocked.yml": {"bad.yml"}, "ok.yml": {"good.yml"},
		"last.yml": {"blocked.yml"}, "done.yml": {"ok.yml"}, "join.yml": {"bad.yml", "good.yml"},
	}
	for _, w := range workflows {
		step := "exit 0"
		if w == "bad.yml" {
			step = "exit 1"
		}
		body := "name: local\non: [push]\njobs:\n  check:\n    runs-on: offline\n    steps:\n      - run: " + step + "\n"
		require.NoError(t, os.WriteFile(filepath.Join(dir, w), []byte(body), 0600))
	}
	result, err := executor.ExecuteWorkflowsWithDependencies(t.Context(), ci.PipelineRequest{
		EventType: ci.EventPush, WorkingDir: dir,
	}, workflows, deps)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.OverallSuccess)
	require.Len(t, result.Results, len(workflows))
	for _, w := range workflows {
		r := result.Results[w]
		require.NotNil(t, r, w)
		require.NoError(t, r.Error, w)
		switch w {
		case "blocked.yml", "last.yml", "join.yml":
			require.True(t, r.Skipped, w)
			require.Nil(t, r.Result, w)
		default:
			require.False(t, r.Skipped, "%s: %s", w, r.SkipReason)
			require.NotNil(t, r.Result, w)
			require.Equal(t, w != "bad.yml", r.Result.Success, "%s: %s", w, r.Result.Output)
		}
	}
}
