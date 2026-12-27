package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vbonnet/dear-agent/internal/gittest"
)

func TestMergeWorkflowDependencies(t *testing.T) {
	for _, name := range []string{"relative", "mixed"} {
		t.Run(name, func(t *testing.T) {
			g := gittest.New(t)
			repo := g.InitRepo(t, t.TempDir())
			g.Run(t, repo, "checkout", "-b", "topic")
			g.Run(t, repo, "commit", "--allow-empty", "-m", "topic")
			g.Run(t, repo, "checkout", "main")
			g.Run(t, repo, "merge", "--no-ff", "--no-commit", "topic")
			report := "report.yml"
			if name == "mixed" {
				report = filepath.Join(repo, report)
			}
			writePolicy(t, repo, fmt.Sprintf(`version: v1
default:
  timeout_minutes: 1
  failure_behavior: block
  parallel_execution: true
  require_all_passing: true
  required_workflows: [ci.yml, codeql.yml, independent.yml]
  optional_workflows: [%[1]q, notify.yml]
  workflow_dependencies:
    codeql.yml: [ci.yml]
    %[1]q: [codeql.yml]
    notify.yml: [%[1]q]
`, report))

			// A real infrastructure failure on both roots, even on hosts with act.
			bin := t.TempDir()
			git, err := exec.LookPath("git")
			require.NoError(t, err)
			require.NoError(t, os.Symlink(git, filepath.Join(bin, "git")))
			t.Chdir(repo)
			t.Setenv("PATH", bin)
			t.Setenv("SKIP_CI_GATES", "")
			withArgs(t, []string{"pre-merge-commit"})
			var code int
			out := captureStdout(t, func() { code = run() })
			require.Equal(t, 1, code, out)
			require.Contains(t, out, "ci.yml - infrastructure error")
			require.Contains(t, out, "independent.yml - infrastructure error")
			require.Contains(t, out, "codeql.yml - skipped")
			require.Contains(t, out, report+" - skipped")
			require.Contains(t, out, "notify.yml - skipped")
		})
	}
}
