package main

import (
	"bytes"
	"debug/buildinfo"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

var root = filepath.Join("..", "..")

var (
	// A tool's row in the README's first table opens with its command, linked.
	readmeToolRe = regexp.MustCompile("(?m)^\\| \\[`([a-z-]+)[^`]*`\\]")
	// The README also installs commands by their full path.
	readmeInstallRe = regexp.MustCompile(`(?m)^go install ` + regexp.QuoteMeta(module) + `/(\S+)@`)
	// A version that the linker is meant to replace.
	devVersionRe = regexp.MustCompile(`(?m)^\s*(?:var\s+)?([vV]ersion)\s*(?:string\s*)?=\s*"dev"`)
)

func TestShipsEveryCommandTheReadmeOffers(t *testing.T) {
	readme, err := os.ReadFile(filepath.Join(root, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	shipped := map[string]bool{}
	for _, pkg := range commands {
		shipped[path.Base(pkg)] = true
	}
	tools := readmeToolRe.FindAllStringSubmatch(string(readme), -1)
	installs := readmeInstallRe.FindAllStringSubmatch(string(readme), -1)
	if len(tools) == 0 || len(installs) == 0 {
		t.Fatalf("found %d tools and %d installs in the README; a pattern here no longer matches it", len(tools), len(installs))
	}
	for _, m := range tools {
		if !shipped[m[1]] {
			t.Errorf("the README's table offers %s, but a release doesn't ship it", m[1])
		}
	}
	for _, m := range installs {
		if !slices.Contains(commands, m[1]) {
			t.Errorf("the README installs %s, but a release doesn't ship it", m[1])
		}
	}
}

func TestEveryShippedPackageIsACommand(t *testing.T) {
	args := []string{"list", "-f", "{{.Name}} {{.ImportPath}}"}
	for _, pkg := range commands {
		args = append(args, "./"+pkg)
	}
	cmd := exec.CommandContext(t.Context(), "go", args...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != len(commands) {
		t.Errorf("go list found %d packages for %d commands", len(lines), len(commands))
	}
	for _, line := range lines {
		if !strings.HasPrefix(line, "main ") {
			t.Errorf("not a command: %s", line)
		}
	}
}

// One program for each set of stamp variables. The linker says nothing when a
// name is wrong, so only the built program can show that a stamp arrived.
func TestBuildStampsTheVersion(t *testing.T) {
	if testing.Short() {
		t.Skip("builds three programs")
	}
	host := platform{runtime.GOOS, runtime.GOARCH}
	if !slices.Contains(platforms, host) {
		t.Skip("the release does not ship a native executable for this host")
	}
	marker := stamp{"1.2.3", "abc1234", "2026-01-02T03:04:05Z"}
	for _, tc := range []struct {
		pkg  string
		args []string
		want []string
	}{
		{"agm/cmd/agm", []string{"version"}, []string{marker.version, marker.commit, marker.date}},
		{"engram/cmd/engram", []string{"version"}, []string{marker.version, marker.commit, marker.date}},
		// wayfinder has no version command. It opens with its version instead.
		{"wayfinder/cmd/wayfinder", []string{"completion", "bash"}, []string{"wayfinder " + marker.version + " "}},
	} {
		t.Run(path.Base(tc.pkg), func(t *testing.T) {
			if !slices.Contains(commands, tc.pkg) {
				t.Fatalf("%s is no longer shipped", tc.pkg)
			}
			dir := t.TempDir()
			var log bytes.Buffer
			if err := build(t.Context(), root, dir, []string{tc.pkg}, []platform{host}, marker, &log); err != nil {
				t.Fatalf("%v\n%s", err, &log)
			}
			cmd := exec.CommandContext(t.Context(), filepath.Join(dir, outputName(tc.pkg, host)), tc.args...)
			cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Errorf("%v: %v\n%s", tc.args, err, out)
			}
			for _, want := range tc.want {
				if !strings.Contains(string(out), want) {
					t.Errorf("the output doesn't say %q:\n%.500s", want, out)
				}
			}
		})
	}
}

// A shipped program that keeps a version of its own, outside stampVariables,
// would call a release "dev".
func TestEveryVersionVariableIsStamped(t *testing.T) {
	args := []string{"list", "-deps", "-f", "{{with .Module}}{{if .Main}}{{$.ImportPath}}\t{{$.Dir}}{{end}}{{end}}"}
	for _, pkg := range commands {
		args = append(args, "./"+pkg)
	}
	cmd := exec.CommandContext(t.Context(), "go", args...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	stamped := map[string]bool{}
	for _, v := range stampVariables {
		stamped[module+"/"+v.version] = true
	}
	found := 0
	for line := range strings.SplitSeq(string(out), "\n") {
		importPath, dir, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			src, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range devVersionRe.FindAllStringSubmatch(string(src), -1) {
				found++
				if name := importPath + "." + m[1]; !stamped[name] {
					t.Errorf("%s starts as \"dev\" and a release doesn't stamp it", name)
				}
			}
		}
	}
	if found != len(stampVariables) {
		t.Errorf("found %d version variables in the source, want the %d that are stamped", found, len(stampVariables))
	}
}

// fixtureModule is a small module with one command that compiles and one that
// doesn't.
func fixtureModule(t *testing.T) string {
	t.Helper()
	return writeFiles(t, map[string]string{
		"go.mod":             "module example.com/fixture\n\ngo 1.21\n",
		"cmd/hello/main.go":  "package main\n\nfunc main() {}\n",
		"cmd/broken/main.go": "package main\n\nfunc main() { undefined() }\n",
	})
}

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, src := range files {
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func fileNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// The names are written out here, because people download by them.
func TestBuildsForEveryPlatformUnderItsOwnName(t *testing.T) {
	want := map[string]platform{
		"hello-darwin-amd64": {"darwin", "amd64"},
		"hello-darwin-arm64": {"darwin", "arm64"},
		"hello-linux-amd64":  {"linux", "amd64"},
		"hello-linux-arm64":  {"linux", "arm64"},
	}
	out := t.TempDir()
	var log bytes.Buffer
	if err := build(t.Context(), fixtureModule(t), out, []string{"cmd/hello"}, platforms, stamp{}, &log); err != nil {
		t.Fatalf("%v\n%s", err, &log)
	}
	if got, names := fileNames(t, out), slices.Sorted(maps.Keys(want)); !slices.Equal(got, names) {
		t.Fatalf("built %q, want %q", got, names)
	}
	for name, p := range want {
		info, err := buildinfo.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		settings := map[string]string{}
		for _, s := range info.Settings {
			settings[s.Key] = s.Value
		}
		if got := (platform{settings["GOOS"], settings["GOARCH"]}); got != p {
			t.Errorf("%s is a program for %v", name, got)
		}
	}
}

func TestBuildStopsAtADirectoryInAProgramsPlace(t *testing.T) {
	out := t.TempDir()
	name := outputName("cmd/hello", platforms[0])
	if err := os.Mkdir(filepath.Join(out, name), 0o755); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	err := build(t.Context(), fixtureModule(t), out, []string{"cmd/hello"}, platforms[:1], stamp{}, &log)
	if err == nil || !strings.Contains(err.Error(), name) {
		t.Errorf("err = %v, want one that names %s", err, name)
	}
}

func TestBuildStopsAtAProgramThatDoesNotCompile(t *testing.T) {
	out := t.TempDir()
	var log bytes.Buffer
	err := build(t.Context(), fixtureModule(t), out, []string{"cmd/broken", "cmd/hello"}, platforms, stamp{}, &log)
	if err == nil || !strings.Contains(err.Error(), "broken") {
		t.Errorf("err = %v, want one that names the program", err)
	}
	if built := fileNames(t, out); len(built) != 0 {
		t.Errorf("went on to build %q", built)
	}
}

// The module has the real one's name and commands, but each program only prints
// its stamp, so this can afford to run the way the release does.
func TestRunBuildsEveryProgramWithTheVersionItWasGiven(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program for every command and platform")
	}
	files := map[string]string{
		"go.mod":                 "module " + module + "\n\ngo 1.21\n",
		"pkg/version/version.go": "package version\n\nvar Version, GitCommit string\n",
	}
	for _, pkg := range commands {
		files[pkg+"/main.go"] = "package main\n\nimport \"" + module + "/pkg/version\"\n\n" +
			"func main() { print(version.Version, \" \", version.GitCommit) }\n"
	}
	dir := gittest.InitRepo(t, writeFiles(t, files))
	t.Chdir(dir)

	out := filepath.Join(t.TempDir(), "programs")
	var log bytes.Buffer
	if err := run(t.Context(), []string{"-version", " 1.2.3\t", "-out", out}, &log); err != nil {
		t.Fatalf("%v\n%s", err, &log)
	}
	if got, want := len(fileNames(t, out)), len(commands)*len(platforms); got != want {
		t.Errorf("built %d programs, want %d", got, want)
	}
	// A count alone also accepts misnamed binaries or one command shipped
	// under another's name. Verify the artifacts even on a non-target host.
	for _, p := range platforms {
		for _, pkg := range commands {
			name := path.Base(pkg) + "-" + p.goos + "-" + p.goarch
			info, err := buildinfo.ReadFile(filepath.Join(out, name))
			if err != nil {
				t.Fatal(err)
			}
			if info.Path != module+"/"+pkg {
				t.Errorf("%s contains %s, want %s", name, info.Path, module+"/"+pkg)
			}
		}
	}
	host := platform{runtime.GOOS, runtime.GOARCH}
	if !slices.Contains(platforms, host) {
		// All targets were built, but this host cannot run any of them.
		return
	}
	want := "1.2.3 " + strings.TrimSpace(gittest.Run(t, dir, "rev-parse", "--short", "HEAD"))
	for _, pkg := range commands {
		name := outputName(pkg, host)
		got, err := exec.CommandContext(t.Context(), filepath.Join(out, name)).CombinedOutput()
		if err != nil || string(got) != want {
			t.Errorf("%s says %q (%v), want %q", name, got, err, want)
		}
	}
}

func TestRunNeedsAVersionToken(t *testing.T) {
	// Outside a repository, so going on to look up the commit would fail too.
	t.Chdir(t.TempDir())
	for _, args := range [][]string{nil, {"-version", ""}, {"-version", " \t"}, {"-version", "1.2.3 beta"}, {"-version", "1.2\n3"}} {
		var log bytes.Buffer
		if err := run(t.Context(), args, &log); err == nil || !strings.Contains(err.Error(), "-version") {
			t.Errorf("run(%q) = %v, want an error that asks for -version", args, err)
		}
	}
}
