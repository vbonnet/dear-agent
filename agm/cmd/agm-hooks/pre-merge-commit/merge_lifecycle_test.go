package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vbonnet/dear-agent/internal/gittest"
)

// Re-enter the real command inside Git's hook process. No workflow is executed.
func TestMergePolicyProcess(t *testing.T) {
	if os.Getenv("AGM_TEST_MERGE_POLICY_PROCESS") != "1" {
		return
	}
	os.Args = []string{"pre-merge-commit", "--verbose"}
	if path := os.Getenv("AGM_TEST_ONLY_GIT"); path != "" {
		t.Setenv("PATH", path)
	} else {
		os.Args = append(os.Args, "--dry-run")
	}
	os.Exit(run())
}

func TestMergePolicyLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name                                               string
		badPolicy, pending, missingRunner, chained, sha256 bool
	}{
		{name: "automatic"},
		{name: "automatic SHA256 repository", sha256: true},
		{name: "commit hook preserves pending resolution", pending: true, chained: true, missingRunner: true},
		{name: "missing workflow runner blocks without resetting the index", missingRunner: true},
		{name: "invalid policy blocks automatic merge", badPolicy: true},
		{name: "pending merge in separate git directory", pending: true},
		{name: "manual failure rolls back pending merge", pending: true, missingRunner: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SKIP_CI_GATES", "")
			g := gittest.New(t)
			repo := t.TempDir()
			initArgs := []string{"init", "--initial-branch=main", "--separate-git-dir", filepath.Join(t.TempDir(), "metadata")}
			if tc.sha256 {
				initArgs = append(initArgs, "--object-format=sha256")
			}
			g.Run(t, repo, initArgs...)
			policy := "version: v1\ndefault:\n  required_workflows: [default.yml]\n  failure_behavior: block\n  timeout_minutes: 1\nbranch_policies:\n  main:\n    required_workflows: [target.yml]\n    failure_behavior: block\n    timeout_minutes: 1\n"
			if tc.badPolicy {
				policy = "version: ["
			}
			writePolicy(t, repo, policy)
			g.Run(t, repo, "add", ".ci-policy.yaml")
			g.Run(t, repo, "commit", "-m", "policy")
			base := g.Run(t, repo, "rev-parse", "HEAD")
			g.Run(t, repo, "checkout", "-b", "topic")
			createFile(t, repo, "topic", "from topic")
			g.Run(t, repo, "add", "topic")
			g.Run(t, repo, "commit", "-m", "topic")
			g.Run(t, repo, "checkout", "main")
			createFile(t, repo, "local", "untouched")

			exe, err := os.Executable()
			require.NoError(t, err)
			hook := filepath.Join(g.HooksDir, "pre-merge-commit")
			require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\nexec \"$AGM_TEST_GATE_BIN\" -test.run=^TestMergePolicyProcess$\n"), 0700))
			args := []string{"merge", "--no-ff", "--no-edit", "topic"}
			if tc.pending {
				g.Run(t, repo, "merge", "--no-ff", "--no-commit", "topic")
				args = []string{"hook", "run", "pre-merge-commit"}
				if tc.chained {
					// Git normally uses only pre-commit here. Some installations
					// also route an existing merge through the same policy check.
					require.NoError(t, os.Link(hook, filepath.Join(g.HooksDir, "pre-commit")))
					createFile(t, repo, "topic", "resolved")
					g.Run(t, repo, "add", "topic")
					args = []string{"commit", "--no-edit"}
				}
			}
			cmd := g.Command(repo, args...)
			manual := tc.pending && tc.missingRunner && !tc.chained
			if manual {
				cmd = exec.CommandContext(t.Context(), exe, "-test.run=^TestMergePolicyProcess$")
				cmd.Dir = repo
				cmd.Env = g.Env()
			}
			cmd.Env = append(cmd.Env, "AGM_TEST_GATE_BIN="+exe, "AGM_TEST_MERGE_POLICY_PROCESS=1")
			if tc.missingRunner {
				bin := t.TempDir()
				git, err := exec.LookPath("git")
				require.NoError(t, err)
				require.NoError(t, os.Symlink(git, filepath.Join(bin, "git")))
				cmd.Env = append(cmd.Env, "AGM_TEST_ONLY_GIT="+bin)
			}
			output, err := cmd.CombinedOutput()
			if tc.badPolicy || tc.missingRunner {
				require.Error(t, err, "%s", output)
				if tc.badPolicy {
					require.Contains(t, string(output), "Failed to load CI policy")
				} else {
					require.Contains(t, string(output), "CI gates failed")
					if manual {
						require.Error(t, g.Command(repo, "rev-parse", "--verify", "MERGE_HEAD").Run())
						require.Empty(t, g.Run(t, repo, "status", "--porcelain", "--untracked-files=no"))
					} else {
						want := "from topic"
						if tc.chained {
							want = "resolved"
						}
						require.Equal(t, want, g.Run(t, repo, "show", ":topic"))
					}
				}
				require.Equal(t, base, g.Run(t, repo, "rev-parse", "HEAD"))
			} else {
				require.NoError(t, err, "%s", output)
				require.Contains(t, string(output), "Dry-run mode")
				require.Contains(t, string(output), "target.yml")
				if !tc.pending {
					require.Len(t, strings.Fields(g.Run(t, repo, "rev-list", "--parents", "-1", "HEAD")), 3)
				}
			}
			data, err := os.ReadFile(filepath.Join(repo, "local"))
			require.NoError(t, err)
			require.Equal(t, "untouched", string(data))
		})
	}
}

func TestNonMergeInvocationsSkipPolicy(t *testing.T) {
	g := gittest.New(t)
	repo := t.TempDir()
	g.Run(t, repo, "init", "--initial-branch=main")
	writePolicy(t, repo, "version: [")
	exe, err := os.Executable()
	require.NoError(t, err)
	index := "GIT_INDEX_FILE=" + filepath.Join(repo, ".git", "index")
	for name, env := range map[string][]string{
		"index only":  {index},
		"head only":   {"GITHEAD_" + strings.Repeat("a", 40) + "=topic"},
		"short head":  {index, "GITHEAD_abc123=topic"},
		"nonhex head": {index, "GITHEAD_" + strings.Repeat("z", 40) + "=topic"},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestMergePolicyProcess$")
			cmd.Dir = repo
			cmd.Env = append(g.Env(), "AGM_TEST_MERGE_POLICY_PROCESS=1")
			cmd.Env = append(cmd.Env, env...)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", out)
			require.Contains(t, string(out), "Not a merge commit")
		})
	}
}
