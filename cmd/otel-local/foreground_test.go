package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// isolateHome points HOME and the XDG cache at a fresh temp dir so the managed
// config location and the dear-agent cache resolve inside the test.
func isolateHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")
	return home
}

// configArg returns the value following --config in a collector command line.
func configArg(t *testing.T, args []string) string {
	t.Helper()
	i := slices.Index(args, "--config")
	if i < 0 || i+1 >= len(args) {
		t.Fatalf("collector command %q does not pass --config (JAEGER-CFG-05)", args)
	}
	return args[i+1]
}

// TestForegroundCommandPassesManagedConfig covers JAEGER-CFG-05 on the path
// cmdUp actually executes: when dear-deploy has staged the collector config,
// the foreground collector must be started with exactly that file.
func TestForegroundCommandPassesManagedConfig(t *testing.T) {
	isolateHome(t)
	managed := managedConfigLocation()
	if err := os.MkdirAll(filepath.Dir(managed), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managed, []byte("service: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	proc, err := foregroundCommand("/opt/jaeger")
	if err != nil {
		t.Fatalf("foregroundCommand: %v", err)
	}
	if proc.Args[0] != "/opt/jaeger" {
		t.Errorf("collector binary = %q, want /opt/jaeger", proc.Args[0])
	}
	if got := configArg(t, proc.Args); got != managed {
		t.Errorf("--config = %q, want the managed config %q", got, managed)
	}
}

// TestForegroundCommandFallsBackToLoopbackConfig covers JAEGER-CFG-05 when no
// managed config is staged (a fresh host, or Linux, where the macOS staging path
// never exists). The collector must still get the loopback-pinned config from
// deploy/jaeger/config.yaml instead of Jaeger's all-interface defaults.
func TestForegroundCommandFallsBackToLoopbackConfig(t *testing.T) {
	isolateHome(t)
	if _, ok := managedConfigPath(); ok {
		t.Fatal("test setup: a managed config unexpectedly exists")
	}

	proc, err := foregroundCommand("/opt/jaeger")
	if err != nil {
		t.Fatalf("foregroundCommand: %v", err)
	}
	cfg := configArg(t, proc.Args)
	got, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatalf("fallback config %q is not readable: %v", cfg, err)
	}
	want, err := os.ReadFile(jaegerConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("fallback config %q differs from deploy/jaeger/config.yaml", cfg)
	}
}

// TestInstallVerifiedPublishesAnExecutable guards the activation order: the
// binary must already be executable when it is renamed into the launch path,
// so an interruption between the two steps can never publish a 0600 file that
// locateJaeger and the launch agent would then skip.
func TestInstallVerifiedPublishesAnExecutable(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "cache", "jaeger")
	body := []byte("#!/bin/sh\necho jaeger\n")
	sum := sha256.Sum256(body)

	orig := publishFile
	t.Cleanup(func() { publishFile = orig })
	var observed bool
	publishFile = func(src, dst string) error {
		observed = true
		if !isExecutable(src) {
			t.Errorf("staged binary %s was published before it was made executable", src)
		}
		return orig(src, dst)
	}

	if err := installVerified(tarWithJaeger(t, body), hex.EncodeToString(sum[:]), dst); err != nil {
		t.Fatalf("installVerified: %v", err)
	}
	if !observed {
		t.Fatal("installVerified did not publish through publishFile")
	}
	if !isExecutable(dst) {
		t.Error("installed binary is not executable")
	}
}

// TestCitedRequirementsExist keeps the requirement IDs cited in this command's
// source traceable: every OTEL-LOCAL-NN and JAEGER-CFG-NN mentioned must be
// defined in the SPEC that owns that prefix.
func TestCitedRequirementsExist(t *testing.T) {
	specs := map[string]string{
		"OTEL-LOCAL": "SPEC.md",
		"JAEGER-CFG": filepath.Join("..", "..", "deploy", "jaeger", "SPEC.md"),
	}
	defined := map[string]bool{}
	for _, path := range specs {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`\*\*([A-Z-]+-\d+)\*\*`).FindAllStringSubmatch(string(raw), -1) {
			defined[m[1]] = true
		}
	}

	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	cite := regexp.MustCompile(`\b(?:OTEL-LOCAL|JAEGER-CFG)-\d+\b`)
	for _, src := range sources {
		raw, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range cite.FindAllString(string(raw), -1) {
			if !defined[id] {
				t.Errorf("%s cites %s, which no owning SPEC defines", src, id)
			}
		}
	}
}

// TestInstallTargetSyncsOnlyJaegerArtifacts keeps `make
// install-jaeger-launchagent` scoped: an unqualified `dear-deploy sync`
// reconciles the whole manifest, replacing unrelated launch agents and hooks
// while the target reports only Jaeger staging.
func TestInstallTargetSyncsOnlyJaegerArtifacts(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(raw), "\ninstall-jaeger-launchagent:")
	if !ok {
		t.Fatal("Makefile has no install-jaeger-launchagent target")
	}
	recipe, _, _ := strings.Cut(rest, "\n\n")

	var syncs []string
	for line := range strings.SplitSeq(recipe, "\n") {
		if strings.Contains(line, "dear-deploy sync") {
			syncs = append(syncs, line)
		}
	}
	if len(syncs) == 0 {
		t.Fatal("install-jaeger-launchagent no longer stages through dear-deploy sync (JAEGER-CFG-04)")
	}
	for _, line := range syncs {
		_, names, _ := strings.Cut(line, "dear-deploy sync")
		got := strings.Fields(names)
		slices.Sort(got)
		want := []string{"com.jaegertracing.jaeger", "jaeger-collector-config"}
		if !slices.Equal(got, want) {
			t.Errorf("dear-deploy sync selects %q, want exactly %q", got, want)
		}
	}
}
