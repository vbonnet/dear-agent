package validator

import (
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/boundedexec"
)

// writeHalfBrokenGoModule writes a Go module with one passing test and one
// failing one, so any run that lets the gate pass has left a test out.
func writeHalfBrokenGoModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "go.mod"), "module halfbroken\n\ngo 1.24\n")
	mustWrite(t, filepath.Join(dir, "half.go"), "package halfbroken\n")
	mustWrite(t, filepath.Join(dir, "half_test.go"), `package halfbroken

import "testing"

func TestHello(t *testing.T) {}

func TestBroken(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	t.Fatal("broken")
}
`)
	return dir
}

// narrowingGoFlags are GOFLAGS values that, inherited by the gate's go command,
// let a commit with a failing test pass: each was checked against go test.
var narrowingGoFlags = []string{
	"-run=TestHello",
	"-test.skip=TestBroken",
	"--short",
	"-count=0",
	"-list=.",
	"-exec=true",
	"-n",
	"-tags=x -run=TestHello",
}

// TestBuildTestsIgnoreGoFlagsThatNarrowTheRun is the regression test for BUILD
// accepting a commit whose tests fail when GOFLAGS in Wayfinder's environment
// selected only the passing ones. Both of BUILD's Go test runs must still fail.
func TestBuildTestsIgnoreGoFlagsThatNarrowTheRun(t *testing.T) {
	dir := writeHalfBrokenGoModule(t)
	for _, flags := range narrowingGoFlags {
		t.Run(flags, func(t *testing.T) {
			t.Setenv("GOFLAGS", flags)
			res, err := runTests(dir, "go")
			if err != nil {
				t.Fatalf("runTests: %v", err)
			}
			if res.Success {
				t.Errorf("BUILD tests passed with GOFLAGS=%q although TestBroken fails:\n%s", flags, res.Output)
			}
			if err := runTestCommand(dir, "go", goGateEnv(dir, "go")); err == nil {
				t.Errorf("Gate 9 tests passed with GOFLAGS=%q although TestBroken fails", flags)
			}
		})
	}
}

// TestBuildTestsIgnoreNarrowingGoFlagsFromTheGoEnvFile covers GOFLAGS set with
// `go env -w`, which the go command reads from its env file when the variable
// is unset or empty, so dropping the variable alone is not enough.
func TestBuildTestsIgnoreNarrowingGoFlagsFromTheGoEnvFile(t *testing.T) {
	dir := writeHalfBrokenGoModule(t)
	envFile := filepath.Join(t.TempDir(), "env")
	mustWrite(t, envFile, "GOFLAGS=-run=TestHello\n")
	t.Setenv("GOENV", envFile)
	t.Setenv("GOFLAGS", "")

	res, err := runTests(dir, "go")
	if err != nil {
		t.Fatalf("runTests: %v", err)
	}
	if res.Success {
		t.Errorf("BUILD tests passed with -run from the go env file:\n%s", res.Output)
	}
	if err := runTestCommand(dir, "go", goGateEnv(dir, "go")); err == nil {
		t.Error("Gate 9 tests passed with -run from the go env file")
	}
}

// TestBuildCompilesIgnoreGoFlagsThatSkipTheBuild covers -n, which makes go
// build print its commands instead of compiling, so a broken module "builds".
func TestBuildCompilesIgnoreGoFlagsThatSkipTheBuild(t *testing.T) {
	dir := writeBrokenGoProject(t)
	t.Setenv("GOFLAGS", "-n")

	if res := runBuild(dir, "go"); res.Success {
		t.Errorf("BUILD build passed with GOFLAGS=-n on code that does not compile:\n%s", res.Output)
	}
	if err := runBuildCommand(dir, "go", goGateEnv(dir, "go")); err == nil {
		t.Error("Gate 9 build passed with GOFLAGS=-n on code that does not compile")
	}
}

// TestBuildTestsKeepGoFlagsThatOnlyConfigureTheBuild checks the other side:
// flags that say how to fetch modules and which build tags apply still reach
// the go command. A test file built only with a tag shows that the tag got
// through, and a module that passes still passes with the other kept flags.
func TestBuildTestsKeepGoFlagsThatOnlyConfigureTheBuild(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "go.mod"), "module tagged\n\ngo 1.24\n")
	mustWrite(t, filepath.Join(dir, "tagged.go"), "package tagged\n")
	mustWrite(t, filepath.Join(dir, "tagged_test.go"), "package tagged\n\nimport \"testing\"\n\nfunc TestPlain(t *testing.T) {}\n")
	mustWrite(t, filepath.Join(dir, "broken_test.go"), "//go:build wfbroken\n\npackage tagged\n\nimport \"testing\"\n\nfunc TestTagged(t *testing.T) { t.Fatal(\"tagged\") }\n")

	t.Setenv("GOFLAGS", "-mod=mod -modcacherw -buildvcs=false -trimpath -p=2")
	if res, err := runTests(dir, "go"); err != nil || !res.Success {
		t.Fatalf("BUILD tests failed with only build-configuring GOFLAGS: err %v\n%s", err, res.Output)
	}
	if err := runTestCommand(dir, "go", goGateEnv(dir, "go")); err != nil {
		t.Fatalf("Gate 9 tests failed with only build-configuring GOFLAGS: %v", err)
	}

	t.Setenv("GOFLAGS", "-tags=wfbroken -run=TestPlain")
	if res, err := runTests(dir, "go"); err != nil || res.Success {
		t.Errorf("BUILD tests passed although -tags=wfbroken selects a failing test: err %v\n%s", err, res.Output)
	}
	if err := runTestCommand(dir, "go", goGateEnv(dir, "go")); err == nil {
		t.Error("Gate 9 tests passed although -tags=wfbroken selects a failing test")
	}
}

func TestKeptGoFlags(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"", ""},
		{"-run=TestHello", ""},
		{"-mod=mod -run=TestHello -tags=a,b", "-mod=mod -tags=a,b"},
		{"--mod=vendor -test.run=X -test.count=0", "--mod=vendor"},
		{"-race -exec=true -toolexec=x -overlay=o.json -modfile=alt.mod -vet=off", "-race"},
		{"  -buildvcs=false\t-trimpath\n-p=4 ", "-buildvcs=false -trimpath -p=4"},
		{`'-tags=a b' -skip=X`, `'-tags=a b'`},
		{`"-tags=it's on" -c`, `"-tags=it's on"`},
		{"not-a-flag -modcacherw", "-modcacherw"},
		{"-mod=mod '-tags=a", ""},
	}
	for _, tt := range tests {
		if got := keptGoFlags(tt.in); got != tt.want {
			t.Errorf("keptGoFlags(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// writeTaggedGoModule writes a Go module whose only failing test is built with
// the wfbroken tag, so a run passes without the tag and fails with it.
func writeTaggedGoModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "go.mod"), "module tagged\n\ngo 1.24\n")
	mustWrite(t, filepath.Join(dir, "tagged.go"), "package tagged\n")
	mustWrite(t, filepath.Join(dir, "tagged_test.go"), "package tagged\n\nimport \"testing\"\n\nfunc TestPlain(t *testing.T) {}\n")
	mustWrite(t, filepath.Join(dir, "broken_test.go"), "//go:build wfbroken\n\npackage tagged\n\nimport \"testing\"\n\nfunc TestTagged(t *testing.T) { t.Fatal(\"tagged\") }\n")
	return dir
}

// TestBuildTestsKeepGoFlagsOnEveryLine covers a GOFLAGS value that spans
// lines. The go command splits it on any white space, newlines included, so a
// build tag on the first line still applies when a later line holds a flag the
// gate drops, and the gate must keep it too.
func TestBuildTestsKeepGoFlagsOnEveryLine(t *testing.T) {
	dir := writeTaggedGoModule(t)
	t.Setenv("GOFLAGS", "-tags=wfbroken\n-run=TestPlain")

	if got, want := effectiveGoFlags(dir), "-tags=wfbroken\n-run=TestPlain"; got != want {
		t.Errorf("effectiveGoFlags = %q, want %q", got, want)
	}
	if res, err := runTests(dir, "go"); err != nil || res.Success {
		t.Errorf("BUILD tests passed although -tags=wfbroken on the first line selects a failing test: err %v\n%s", err, res.Output)
	}
	if err := runTestCommand(dir, "go", goGateEnv(dir, "go")); err == nil {
		t.Error("Gate 9 tests passed although -tags=wfbroken on the first line selects a failing test")
	}
}

// TestCodeVerificationCacheIsBoundToKeptGoFlags covers Gate 9's cache: a pass
// recorded without a build tag must not stand for a run whose kept GOFLAGS add
// the tag, because the tag changes which files are built and tested.
func TestCodeVerificationCacheIsBoundToKeptGoFlags(t *testing.T) {
	dir := writeTaggedGoModule(t)
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "")
	if err := validateCodeDeliverables("BUILD", dir, nil); err != nil {
		t.Fatalf("Gate 9 failed without the tag, where every test passes: %v", err)
	}

	t.Setenv("GOFLAGS", "-tags=wfbroken")
	if err := validateCodeDeliverables("BUILD", dir, nil); err == nil {
		t.Error("Gate 9 reused a pass cached without -tags=wfbroken, which selects a failing test")
	}

	// Going back to the flags the pass was recorded with may use it again.
	t.Setenv("GOFLAGS", "")
	if err := validateCodeDeliverables("BUILD", dir, nil); err != nil {
		t.Errorf("Gate 9 failed without the tag after a failing tagged run: %v", err)
	}
}

// TestGoGateEnvChangesOnlyGoFlags runs a child the way the gates do, in a
// project directory other than Wayfinder's own. boundedexec adds Env to the
// environment the child inherits, so goGateEnv must set GOFLAGS and nothing
// else: a copy of Wayfinder's whole environment would put back its PWD over
// the one that follows the child's directory. Run this test again as the
// child so it can check the raw values without printing the environment.
func TestGoGateEnvChangesOnlyGoFlags(t *testing.T) {
	if flag.Arg(0) == "check-go-gate-env" {
		for name, want := range map[string]string{
			"PWD":                      flag.Arg(1),
			"GOFLAGS":                  "-p=2",
			"WAYFINDER_GATE_UNRELATED": "inherited",
		} {
			if os.Getenv(name) != want {
				t.Errorf("child received unexpected %s", name)
			}
		}
		return
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("PWD", t.TempDir())
	t.Setenv("GOENV", "off")
	t.Setenv("GOFLAGS", "-p=2 -run=TestOne")
	t.Setenv("WAYFINDER_GATE_UNRELATED", "inherited")

	wantPWD := dir
	if runtime.GOOS == "windows" || runtime.GOOS == "plan9" {
		wantPWD = os.Getenv("PWD") // os/exec leaves PWD alone on these platforms.
	}
	res := boundedexec.Command{
		Dir:      dir,
		Label:    "gate environment",
		Name:     exe,
		Args:     []string{"-test.run=^" + t.Name() + "$", "--", "check-go-gate-env", wantPWD},
		Timeout:  time.Minute,
		Env:      goGateEnv(dir, "go"),
		Progress: io.Discard,
	}.Run()
	if res.Err != nil {
		t.Fatalf("check gate environment: %v\n%s", res.Err, res.Output)
	}
}

func TestGoEnvJSONValue(t *testing.T) {
	tests := []struct {
		name, out, want string
		ok              bool
	}{
		{"plain", "{\n\t\"GOFLAGS\": \"-mod=mod\"\n}\n", "-mod=mod", true},
		{"lines", "{\n\t\"GOFLAGS\": \"-tags=a\\n-run=X\"\n}\n", "-tags=a\n-run=X", true},
		{"note first", "go: downloading go1.27.5 (linux/amd64)\n{\n\t\"GOFLAGS\": \"-race\"\n}\n", "-race", true},
		{"empty", "{\n\t\"GOFLAGS\": \"\"\n}\n", "", true},
		{"no object", "go: something failed\n", "", false},
		{"other variable", "{\n\t\"GOOS\": \"linux\"\n}\n", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := goEnvJSONValue(tt.out, "GOFLAGS")
			if got != tt.want || ok != tt.ok {
				t.Errorf("goEnvJSONValue = %q, %v; want %q, %v", got, ok, tt.want, tt.ok)
			}
		})
	}
}

// TestGate9UsesTheFlagsItCaches covers a go env file that changes while Gate 9
// runs. The gate must build and test with the same GOFLAGS that it stores with
// the pass; otherwise it can store a pass under flags its commands never used,
// and a later run with those flags reuses it. A wrapper around the go command
// empties the go env file right after each `go env` probe, so a second probe
// would see other flags than the first.
func TestGate9UsesTheFlagsItCaches(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the go wrapper is a shell script")
	}
	dir := writeTaggedGoModule(t)
	bin := t.TempDir()
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REAL_GO", realGo)
	t.Setenv("GOFLAGS", "")
	cfg := filepath.Join(bin, "config")
	t.Setenv("GOENV", cfg)
	const script = `#!/bin/sh
set -e
"$REAL_GO" "$@"
if [ "$1" = env ]; then : > "$GOENV"; fi
`
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	// Each run starts with -tags=wfbroken in the go env file, which selects a
	// failing test, so each run must fail, the second one included.
	for run := 1; run <= 2; run++ {
		mustWrite(t, cfg, "GOFLAGS=-tags=wfbroken\n")
		err := validateCodeDeliverables("BUILD", dir, nil)
		if err == nil || !strings.Contains(err.Error(), "TestTagged") {
			t.Errorf("run %d: want Gate 9 to fail on TestTagged, got %v", run, err)
		}
	}
}

func TestGate9RechecksGoPassBeforeSharedFlags(t *testing.T) {
	dir := writeTaggedGoModule(t)
	t.Setenv("GOFLAGS", "-tags=wfbroken")
	t.Setenv("GOENV", "off")
	files, err := findCodeFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, hash, _ := checkCodeVerificationCache(dir, dir, files)
	// Older entries recorded a separate probe, even when go test ran
	// without the failing tag. Reproduce one of those stored passes.
	if err := cacheVerifiedPass(dir, dir, hash, "GOFLAGS=-tags=wfbroken"); err != nil {
		t.Fatal(err)
	}
	if _, _, hit := checkCodeVerificationCache(dir, dir, files); !hit {
		t.Fatal("missing legacy pass")
	}
	if err := validateCodeDeliverables("BUILD", dir, nil); err == nil || !strings.Contains(err.Error(), "TestTagged") {
		t.Errorf("want failure of TestTagged despite old pass, got %v", err)
	}
}
