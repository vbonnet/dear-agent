package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

const (
	gitPolicyProbeTimeout        = 30 * time.Second
	gitPolicyProbeCleanupReserve = time.Second
	gitPolicyProbeStartedMarker  = ".specaudit-git-policy-started"
)

func TestGitWallTimeIsBounded(t *testing.T) {
	requireLinuxCallerSelectedGit(t)
	fakeBin := t.TempDir()
	fakeGit := filepath.Join(fakeBin, "git")
	if err := os.WriteFile(fakeGit, []byte("#!/bin/sh\nwhile :; do :; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	executable := resolveTestExecutable(t, fakeGit)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := gitBytesWithContext(ctx, executable, t.TempDir(), 64, nil, "version")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("gitBytesWithContext() error = %v, want deterministic wall-time rejection", err)
	}
}

func TestGitCommandPolicyDisablesLazyFetchAndAmbientRouting(t *testing.T) {
	helper := filepath.Join(realTempDir(t), "record-git-policy")
	script := strings.Join([]string{
		"#!/bin/sh",
		": > " + gitPolicyProbeStartedMarker,
		"printf '%s\\n' \"$@\"",
		"printf 'GIT_NO_LAZY_FETCH=%s\\n' \"${GIT_NO_LAZY_FETCH-}\"",
		"printf 'GIT_ALLOW_PROTOCOL=%s\\n' \"${GIT_ALLOW_PROTOCOL-unset}\"",
		"printf 'GIT_NO_REPLACE_OBJECTS=%s\\n' \"${GIT_NO_REPLACE_OBJECTS-}\"",
		"printf 'GIT_DIR=%s\\n' \"${GIT_DIR-}\"",
		"printf 'GIT_WORK_TREE=%s\\n' \"${GIT_WORK_TREE-}\"",
	}, "\n") + "\n"
	if err := os.WriteFile(helper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "attacker.git"))
	t.Setenv("GIT_WORK_TREE", t.TempDir())
	root := t.TempDir()
	startedMarker := filepath.Join(root, gitPolicyProbeStartedMarker)
	ctx, cancel, budget := newGitPolicyProbeContext(t)
	defer cancel()
	output, err := gitBytesWithContext(ctx, gitExecutable{path: helper}, root, 4096, nil, "rev-parse", "HEAD")
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Git command policy probe exceeded %s: %s: %v", budget, gitPolicyProbeState(startedMarker), err)
	}
	if err != nil {
		t.Fatal(err)
	}
	policy := string(output)
	for _, want := range []string{
		"--no-replace-objects\n-C\n",
		"GIT_NO_LAZY_FETCH=1\n",
		"GIT_ALLOW_PROTOCOL=\n",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_DIR=\n",
		"GIT_WORK_TREE=\n",
	} {
		if !strings.Contains(policy, want) {
			t.Fatalf("Git command policy output %q omitted %q", policy, want)
		}
	}
}

func TestGitPolicyProbeState(t *testing.T) {
	directory := t.TempDir()
	marker := filepath.Join(directory, gitPolicyProbeStartedMarker)
	if got := gitPolicyProbeState(marker); got != "helper did not start; process-start or suite scheduling was delayed" {
		t.Fatalf("missing marker state = %q", got)
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := gitPolicyProbeState(marker); got != "helper started but did not complete" {
		t.Fatalf("present marker state = %q", got)
	}
}

func newGitPolicyProbeContext(t *testing.T) (context.Context, context.CancelFunc, time.Duration) {
	t.Helper()
	budget := gitPolicyProbeTimeout
	if deadline, ok := t.Deadline(); ok {
		available := time.Until(deadline) - gitPolicyProbeCleanupReserve
		if available <= 0 {
			t.Fatalf("Git command policy probe has no time before the test cleanup reserve")
		}
		if available < budget {
			budget = available
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	return ctx, cancel, budget
}

func gitPolicyProbeState(marker string) string {
	_, err := os.Stat(marker)
	switch {
	case err == nil:
		return "helper started but did not complete"
	case errors.Is(err, os.ErrNotExist):
		return "helper did not start; process-start or suite scheduling was delayed"
	default:
		return fmt.Sprintf("helper start state is unreadable: %v", err)
	}
}

func TestInventoryMissingPromisorObjectDoesNotStartLazyFetch(t *testing.T) {
	repo := realTempDir(t)
	gitTest(t, repo, "init", "-q")
	gittest.HardenRepo(t, repo)
	writeTestFile(t, repo, "one/SPEC.md", "# One\n\n**ONE-01** When an audit reads a pinned revision, the system shall fail closed if an object is absent.\n")
	gitTest(t, repo, "add", ".")
	gitTest(t, repo, "commit", "-qm", "promisor fixture")
	revision := strings.TrimSpace(gitTest(t, repo, "rev-parse", "HEAD"))
	missingBlob := strings.TrimSpace(gitTest(t, repo, "rev-parse", revision+":one/SPEC.md"))

	helper := filepath.Join(realTempDir(t), "local-promisor-transport")
	marker := helper + ".started"
	if err := os.WriteFile(helper, []byte("#!/bin/sh\n: > \"$0.started\"\nexit 86\n"), 0o755); err != nil {
		t.Fatalf("write local promisor transport: %v", err)
	}
	gitTest(t, repo, "config", "core.repositoryformatversion", "1")
	gitTest(t, repo, "config", "extensions.partialClone", "origin")
	gitTest(t, repo, "config", "remote.origin.promisor", "true")
	gitTest(t, repo, "config", "remote.origin.partialclonefilter", "blob:none")
	gitTest(t, repo, "config", "remote.origin.url", "ext::"+helper)
	gitTest(t, repo, "config", "protocol.ext.allow", "always")

	objectPath := filepath.Join(repo, ".git", "objects", missingBlob[:2], missingBlob[2:])
	if err := os.Remove(objectPath); err != nil {
		t.Fatalf("remove local promisor object fixture %s: %v", missingBlob, err)
	}
	executable, err := trustedGitExecutable()
	if err != nil {
		t.Fatal(err)
	}
	// readMissingBlobWithout runs Git with the audit's environment minus the
	// named settings, to show what each of them stops.
	readMissingBlobWithout := func(names ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		read := exec.CommandContext(ctx, executable.Path(), "-c", "protocol.ext.allow=always", "--no-replace-objects", "-C", repo, "cat-file", "blob", missingBlob)
		read.Dir = repo
		read.Env = slices.DeleteFunc(cleanGitEnvironment(executable.Path()), func(entry string) bool {
			name, _, _ := strings.Cut(entry, "=")
			return slices.Contains(names, name)
		})
		read.Stdout = io.Discard
		read.Stderr = io.Discard
		read.WaitDelay = maxGitWaitDelay
		_ = read.Run()
	}
	// A Git too old to know GIT_NO_LAZY_FETCH must still start no transport.
	readMissingBlobWithout("GIT_NO_LAZY_FETCH")
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("Git without lazy-fetch control started the promisor transport: %v", err)
	}
	readMissingBlobWithout("GIT_NO_LAZY_FETCH", "GIT_ALLOW_PROTOCOL")
	if _, err := os.Stat(marker); err != nil {
		t.Skipf("installed Git did not exercise the promisor transport control; deterministic command-policy coverage remains active: %v", err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatalf("reset local promisor transport marker: %v", err)
	}

	started := time.Now()
	_, err = inventoryWithLimits(repo, "owner/repo", revision, inventoryLimits{
		corpusBytes: maxCorpusBytes,
		corpusFiles: maxInventoryFiles,
		wallTime:    2 * time.Second,
	})
	if err == nil {
		t.Fatal("inventory accepted a pinned revision with an absent promisor object")
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("missing-object failure exceeded bounded wall time: %s: %v", elapsed, err)
	}
	if !strings.Contains(err.Error(), missingBlob) || !strings.Contains(err.Error(), "missing object") {
		t.Fatalf("inventory error = %v, want bounded missing-object failure for %s", err, missingBlob)
	}
	if _, markerErr := os.Stat(marker); !os.IsNotExist(markerErr) {
		t.Fatalf("absent object started repository-configured promisor transport: %v", markerErr)
	}
}
