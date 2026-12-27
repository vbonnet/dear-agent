package deploy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestRootArtifactInstallerContract exercises the checked-in installer in a
// disposable filesystem. Nothing from the host is mounted in the container.
func TestRootArtifactInstallerContract(t *testing.T) {
	if os.Getenv("DEAR_AGENT_INSTALLER_TEST") != "1" {
		t.Skip("set DEAR_AGENT_INSTALLER_TEST=1 with Docker running")
	}
	installer, err := os.ReadFile("../../scripts/install-root-artifact.sh")
	if err != nil {
		t.Fatal(err)
	}
	const image = "python:3.14-slim@sha256:6d1ef73b35eb9aa9e2e268517bc82e2e8ec7a74dbac397b46c70b020331084d0"
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	start := exec.CommandContext(ctx, "docker", "run", "--rm", "-d", "--network", "none",
		"--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--pids-limit", "64", "--cpus", "1", "--memory", "128m",
		"--tmpfs", "/usr/local/libexec:rw,nodev,nosuid,noexec,mode=0755,size=2m",
		"--tmpfs", "/tmp:rw,nodev,nosuid,noexec,mode=0700,size=4m",
		"--entrypoint", "/bin/sleep", image, "120")
	var stderr bytes.Buffer
	start.Stderr = &stderr
	out, err := start.Output()
	if err != nil {
		t.Fatalf("start isolated installer: %v: %s", err, stderr.String())
	}
	id := strings.TrimSpace(string(out))
	t.Cleanup(func() {
		stopCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if out, err := exec.CommandContext(stopCtx, "docker", "stop", "-t", "1", id).CombinedOutput(); err != nil {
			t.Errorf("stop installer container: %v: %s", err, out)
		}
	})
	run := func(input string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "docker", append([]string{"exec", "-i", id}, args...)...)
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	must := func(input string, args ...string) string {
		t.Helper()
		out, err := run(input, args...)
		if err != nil {
			t.Fatalf("%s: %v: %s", args[0], err, out)
		}
		return out
	}
	const dir = "/usr/local/libexec"
	const stable = dir + "/dear-agent-spec-contract-hook"
	const artifact = "/tmp/fixture"
	const first = "reviewed helper\n"
	const second = "second helper\n"
	digest := func(content string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(content))) }
	invoke := func(mode, content, target string) error {
		out, err := run(mode+"\n", "/bin/sh", "-c", string(installer),
			"dear-agent-root-artifact-installer", artifact, digest(content), "0", target)
		if err != nil {
			return fmt.Errorf("%s %s: %w: %s", mode, target, err, out)
		}
		return nil
	}
	count := func(want int) {
		t.Helper()
		entries := must("", "ls", "-A", dir)
		if strings.Count(entries, "\n") != want {
			t.Fatalf("expected %d names, found %q", want, entries)
		}
	}
	verify := func(name, content string, links int) string {
		t.Helper()
		if got := must("", "cat", name); got != content {
			t.Fatalf("%s contents = %q", name, got)
		}
		stat := must("", "stat", "-c", "%u:%a:%h:%i", name)
		inode, ok := strings.CutPrefix(stat, fmt.Sprintf("0:755:%d:", links))
		if !ok {
			t.Fatalf("%s owner/mode/links/inode = %q", name, stat)
		}
		return inode
	}
	must(first, "tee", artifact)
	var exit *exec.ExitError
	if err := invoke("PROBE", first, stable); !errors.As(err, &exit) || exit.ExitCode() != 42 {
		t.Fatalf("expected probe exit 42, got %v", err)
	}
	count(0)
	// Do not publish an unconfirmed artifact, even on an otherwise clean host.
	if err := invoke("INSTALL", second, stable); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("expected staged digest rejection, got %v", err)
	}
	count(0)
	must("", "chmod", "0777", dir)
	if err := invoke("INSTALL", first, stable); !errors.As(err, &exit) || exit.ExitCode() != 2 {
		t.Fatalf("expected writable ancestry rejection, got %v", err)
	}
	count(0)
	must("", "chmod", "0755", dir)
	results := make(chan error, 6)
	for range cap(results) {
		go func() { results <- invoke("INSTALL", first, stable) }()
	}
	for range cap(results) {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	count(2)
	pinned := stable + "." + digest(first)
	winner := verify(pinned, first, 2)
	checkWinner := func() {
		t.Helper()
		if verify(stable, first, 2) != winner || verify(pinned, first, 2) != winner {
			t.Fatal("the stable and pinned names must retain the winning inode")
		}
	}
	checkWinner()
	if err := invoke("INSTALL", first, stable); err != nil {
		t.Fatal(err)
	}
	checkWinner()
	count(2)
	must(second, "tee", artifact)
	conflict := stable + "." + digest(second)
	must("different content\n", "tee", conflict)
	must("", "chmod", "755", conflict)
	if err := invoke("INSTALL", second, stable); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("expected digest conflict, got %v", err)
	}
	verify(conflict, "different content\n", 1)
	checkWinner()
	count(3)
	for _, helper := range []string{"codex-hook-json", "bead-close-guard"} {
		target := dir + "/dear-agent-" + helper
		if err := invoke("INSTALL", second, target); err != nil {
			t.Fatal(err)
		}
		verify(target, second, 1)
	}
	count(5)
	t.Log("Verified probe, concurrent publication, exact reuse, conflict preservation and both standalone helpers.")
}
