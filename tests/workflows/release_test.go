package workflows_test

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// The release workflow only runs when someone pushes a version tag, so a mistake
// in it would first show on a public release page. These tests read it on every
// pull request instead. tools/release-build tests what the release holds.

const notesCheck = "Check release notes"

// releaseWorkflow lists every setting that these tests follow. Another one, like
// a second trigger, or a step's if or continue-on-error, could release at the
// wrong time, skip a step or go on after a failure, so readRelease stops at it.
type releaseWorkflow struct {
	Name string `yaml:"name"`
	On   struct {
		Push struct {
			Tags []string `yaml:"tags"`
		} `yaml:"push"`
	} `yaml:"on"`
	Permissions map[string]string `yaml:"permissions"`
	Jobs        map[string]struct {
		Name    string        `yaml:"name"`
		RunsOn  string        `yaml:"runs-on"`
		Timeout int           `yaml:"timeout-minutes"`
		Steps   []releaseStep `yaml:"steps"`
	} `yaml:"jobs"`
}

type releaseStep struct {
	Name string            `yaml:"name"`
	ID   string            `yaml:"id"`
	Uses string            `yaml:"uses"`
	Run  string            `yaml:"run"`
	Env  map[string]string `yaml:"env"`
	With map[string]string `yaml:"with"`
}

func readRelease(t *testing.T) releaseWorkflow {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf releaseWorkflow
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&wf); err != nil {
		t.Fatalf("release.yml has something these tests don't follow: %v", err)
	}
	return wf
}

func releaseSteps(t *testing.T) []releaseStep {
	t.Helper()
	wf := readRelease(t)
	// Steps in another job wouldn't wait for the notes check.
	if len(wf.Jobs) != 1 {
		t.Fatalf("release.yml has %d jobs; these tests only follow the one named release", len(wf.Jobs))
	}
	return wf.Jobs["release"].Steps
}

func isPublish(s releaseStep) bool {
	return strings.HasPrefix(s.Uses, "softprops/action-gh-release@")
}

func releaseStepIndex(t *testing.T, steps []releaseStep, what string, match func(releaseStep) bool) int {
	t.Helper()
	i := slices.IndexFunc(steps, match)
	if i < 0 {
		t.Fatalf("release.yml has no step for %s", what)
	}
	return i
}

func TestReleaseRunsOnlyForVersionTags(t *testing.T) {
	if got, want := readRelease(t).On.Push.Tags, []string{"v*"}; !slices.Equal(got, want) {
		t.Errorf("a release starts on the tags %q, want %q", got, want)
	}
}

func TestReleaseStopsWhenTheTagHasNoNotes(t *testing.T) {
	steps := releaseSteps(t)
	check := steps[releaseStepIndex(t, steps, "checking the notes", func(s releaseStep) bool {
		return s.Name == notesCheck
	})].Run
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "docs", "releases"), 0o755); err != nil {
		t.Fatal(err)
	}
	for tag, notes := range map[string]string{"v1.2.3": "Notes.\n", "v1.2.4": "", "v1.2.5": " \t\n"} {
		if err := os.WriteFile(filepath.Join(dir, "docs", "releases", tag+".md"), []byte(notes), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, tag string
		wantOK    bool
	}{
		{"written", "v1.2.3", true},
		{"empty", "v1.2.4", false},
		{"blank", "v1.2.5", false},
		{"missing", "v1.2.6", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", check)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GITHUB_REF_NAME="+tc.tag)
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.wantOK {
				t.Errorf("passed = %v, want %v\n%s", err == nil, tc.wantOK, out)
			}
			if !tc.wantOK && !strings.Contains(string(out), "docs/releases/"+tc.tag+".md") {
				t.Errorf("the error doesn't name the file to write: %s", out)
			}
		})
	}
}

func TestReleaseChecksTheNotesFirstAndPublishesThem(t *testing.T) {
	steps := releaseSteps(t)
	check := releaseStepIndex(t, steps, "checking the notes", func(s releaseStep) bool { return s.Name == notesCheck })
	build := releaseStepIndex(t, steps, "building", func(s releaseStep) bool { return strings.Contains(s.Run, "go run ./tools/release-build ") })
	publish := releaseStepIndex(t, steps, "publishing", isPublish)
	if check > build || build > publish {
		t.Errorf("steps run as check %d, build %d, publish %d; want them in that order", check, build, publish)
	}
	with := steps[publish].With
	if want := "docs/releases/${{ github.ref_name }}.md"; with["body_path"] != want {
		t.Errorf("the release's body_path is %q, want the checked file %q", with["body_path"], want)
	}
	// Either of these would add to the written notes or replace them.
	for _, key := range []string{"body", "generate_release_notes"} {
		if v, ok := with[key]; ok {
			t.Errorf("the release also sets %s: %s", key, v)
		}
	}
}

// fakeGo stands in for `go run ./tools/release-build`. It takes the same flags
// and makes one program, which holds the version it was asked to stamp.
const fakeGo = `#!/bin/sh
[ "$1 $2" = "run ./tools/release-build" ] || { echo "unexpected: go $*" >&2; exit 1; }
shift 2
out=dist
while [ $# -gt 0 ]; do
  case "$1" in
    -version) version=$2 ;;
    -out) out=$2 ;;
    *) echo "unexpected flag $1" >&2; exit 1 ;;
  esac
  shift 2
done
mkdir -p "$out" && printf %s "$version" > "$out/hello-linux-amd64"
`

// Runs the workflow's own scripts in order, up to the upload. Each step finds the
// last one's work by a name that they only agree on in release.yml.
func TestReleaseUploadsEveryProgramWithItsChecksum(t *testing.T) {
	dir, bin := t.TempDir(), t.TempDir()
	write := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "docs", "releases", "v1.2.3.md"), "Notes.\n", 0o600)
	write(filepath.Join(bin, "go"), fakeGo, 0o755)
	if _, err := exec.LookPath("sha256sum"); err != nil { // older macOS
		write(filepath.Join(bin, "sha256sum"), "#!/bin/sh\nexec shasum -a 256 \"$@\"\n", 0o755)
	}

	steps := releaseSteps(t)
	publish := releaseStepIndex(t, steps, "publishing", isPublish)
	outputs := map[string]string{}
	expand := func(s string) string {
		for name, value := range outputs {
			s = strings.ReplaceAll(s, "${{ "+name+" }}", value)
		}
		return s
	}
	for _, step := range steps[:publish] {
		if step.Run == "" {
			continue
		}
		outputFile := filepath.Join(t.TempDir(), "output")
		write(outputFile, "", 0o600)
		cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", expand(step.Run))
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
			"GITHUB_REF_NAME=v1.2.3",
			"GITHUB_OUTPUT="+outputFile,
		)
		for name, value := range step.Env {
			cmd.Env = append(cmd.Env, name+"="+expand(value))
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", step.Name, err, out)
		}
		written, err := os.ReadFile(outputFile)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(written)) {
			if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
				outputs["steps."+step.ID+".outputs."+key] = value
			}
		}
	}

	uploaded := map[string]string{}
	for pattern := range strings.FieldsSeq(steps[publish].With["files"]) {
		files, err := filepath.Glob(filepath.Join(dir, filepath.FromSlash(pattern)))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			content, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			uploaded[filepath.Base(file)] = string(content)
		}
	}
	want := map[string]string{
		"hello-linux-amd64": "1.2.3",
		"checksums.txt":     fmt.Sprintf("%x  hello-linux-amd64\n", sha256.Sum256([]byte("1.2.3"))),
	}
	if !maps.Equal(uploaded, want) {
		t.Errorf("the release uploads %q, want %q", uploaded, want)
	}
}
