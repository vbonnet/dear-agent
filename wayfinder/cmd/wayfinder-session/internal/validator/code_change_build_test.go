package validator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// These tests complete BUILD through CanCompletePhase, the way
// `wayfinder session complete-phase BUILD` does, with the phase documents in
// one folder and the code in a separate Git worktree.

const (
	greetBefore = "package greet\n\nfunc Hello() string { return \"hello\" }\n"
	greetAfter  = "package greet\n\nfunc Hello() string { return \"hello\" }\n\nfunc Bye() string { return \"bye\" }\n"
	greetTests  = "package greet\n\nimport \"testing\"\n\nfunc TestHello(t *testing.T) {\n\tif Hello() != \"hello\" {\n\t\tt.Fatal(Hello())\n\t}\n}\n"
	byeTests    = "package greet\n\nimport \"testing\"\n\nfunc TestBye(t *testing.T) {\n\tif Bye() != \"bye\" {\n\t\tt.Fatal(Bye())\n\t}\n}\n"
	brokenTest  = "package greet\n\nimport \"testing\"\n\nfunc TestByeIsPolite(t *testing.T) {\n\tif Bye() != \"goodbye\" {\n\t\tt.Fatal(\"want goodbye, got \" + Bye())\n\t}\n}\n"
)

// newCodeRepo is a Go module whose origin/main has the code before the change
// and whose checked-out branch commits the change.
func newCodeRepo(t *testing.T) fixRepo {
	t.Helper()
	r := fixRepo{dir: canonicalTempDir(t), git: gittest.New(t)}
	r.run(t, "init", "--quiet")
	r.git.HardenRepo(t, r.dir)
	r.commit(t, "start", map[string]string{
		"go.mod":              "module example.com/greet\n\ngo 1.26\n",
		"greet/greet.go":      greetBefore,
		"greet/greet_test.go": greetTests,
	})
	r.run(t, "update-ref", "refs/remotes/origin/main", "HEAD")
	r.run(t, "checkout", "--quiet", "-b", "change")
	r.commit(t, "add Bye", map[string]string{
		"greet/greet.go":    greetAfter,
		"greet/bye_test.go": byeTests,
	})
	return r
}

// canonicalTempDir is a new temporary directory named with its links
// followed, as BUILD's code checks name the repository they run in. On macOS
// the temporary directory itself is reached through a link.
func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := canonicalPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// buildEvidence is a substantive BUILD deliverable with extra Markdown after
// its body.
func buildEvidence(extra string) string {
	return "---\nphase: BUILD\nphase_name: Build\nwayfinder_session_id: code-change\ncreated_at: 2026-12-26T00:00:00Z\n---\n\n# Implementation\n\n" +
		strings.Repeat("The change was implemented as planned and its tests passed. ", 5) + "\n\n" + extra
}

// newSessionDir is a session folder holding only the BUILD deliverable, the
// way a research repository holds a session's phase documents.
func newSessionDir(t *testing.T, extra string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "BUILD-evidence.md"), []byte(buildEvidence(extra)), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// completeBuild runs CanCompletePhase for BUILD and returns its error and
// verification stamp.
func completeBuild(t *testing.T, projectType, repository, projectDir string) (string, error) {
	t.Helper()
	t.Setenv("GOWORK", "off")
	return completeBuildInGoEnv(t, projectType, repository, projectDir)
}

// completeBuildInGoEnv is completeBuild with GOWORK left as the test set it.
func completeBuildInGoEnv(t *testing.T, projectType, repository, projectDir string) (string, error) {
	t.Helper()
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("CLAUDE_CODE_USE_VERTEX", "")
	v := NewValidator(&status.StatusV2{
		SchemaVersion:   status.SchemaVersion,
		ProjectType:     projectType,
		Repository:      repository,
		CurrentWaypoint: status.PhaseV2Build,
		WaypointHistory: []status.WaypointHistory{
			{Name: status.PhaseV2Build, Status: status.WaypointStatusV2InProgress},
		},
	})
	err := v.CanCompletePhase(status.PhaseV2Build, projectDir, "")
	return v.Ledger().Stamp(), err
}

// TestCanCompletePhase_BuildNeedsCode is the defect this gate exists for: a
// feature BUILD whose session folder holds only Markdown used to complete,
// with build and tests recorded as skipped and no code ever built.
func TestCanCompletePhase_BuildNeedsCode(t *testing.T) {
	if testing.Short() {
		t.Skip("completes BUILD through every gate")
	}
	for _, projectType := range []string{status.ProjectTypeFeature, status.ProjectTypeRefactor} {
		t.Run(projectType, func(t *testing.T) {
			stamp, err := completeBuild(t, projectType, "", newSessionDir(t, ""))
			if err == nil {
				t.Fatalf("a %s BUILD with no code completed (verified: %s)", projectType, stamp)
			}
			if !strings.Contains(err.Error(), "## Code change") {
				t.Errorf("the error does not show the section to add:\n%v", err)
			}
		})
	}
}

func TestCanCompletePhase_BuildChecksTheCodeRepo(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in a temporary module")
	}
	repo := newCodeRepo(t)
	base := repo.run(t, "rev-parse", "main")
	head := repo.run(t, "rev-parse", "HEAD")
	sessionDir := newSessionDir(t, "## Code change\n\n- Repo: `"+repo.dir+"`\n- Base: main\n")

	stamp, err := completeBuild(t, status.ProjectTypeFeature, "", sessionDir)
	if err != nil {
		t.Fatalf("a real committed change was rejected: %v", err)
	}
	want := "code-change=passed (" + repo.dir + " " + base[:12] + ".." + head[:12] + ", 2 files)"
	if !strings.Contains(stamp, want) {
		t.Errorf("stamp %q does not name the repository and range: want %q", stamp, want)
	}
	for _, gate := range []string{"build=passed", "tests=passed", "code-verification=passed"} {
		if !strings.Contains(stamp, gate) {
			t.Errorf("stamp %q lacks %s: the gate did not run in the code repository", stamp, gate)
		}
	}
	if dirty := repo.run(t, "status", "--porcelain=v1", "--untracked-files=all"); dirty != "" {
		t.Errorf("checking BUILD left files in the code repository:\n%s", dirty)
	}

	t.Run("a failing test in the code repository", func(t *testing.T) {
		repo.commit(t, "a test that fails", map[string]string{"greet/polite_test.go": brokenTest})
		_, err := completeBuild(t, status.ProjectTypeFeature, "", sessionDir)
		wantRejection(t, err, "tests failed")
	})
}

// A research BUILD changes no code, and keeps the skips it always recorded.
func TestCanCompletePhase_ResearchBuildIsUnchanged(t *testing.T) {
	if testing.Short() {
		t.Skip("completes BUILD through every gate")
	}
	stamp, err := completeBuild(t, status.ProjectTypeResearch, "", newSessionDir(t, ""))
	if err != nil {
		t.Fatalf("a research BUILD was rejected: %v", err)
	}
	want := "none; build=skipped (no recognized project language); tests=skipped (no recognized project language); review=skipped (no review model credentials); code-verification=skipped (no code files)"
	if stamp != want {
		t.Errorf("stamp = %q, want %q", stamp, want)
	}
}

const (
	fixtureTest = "package greet\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestGreetingFixture(t *testing.T) {\n\twant, err := os.ReadFile(\"testdata/greeting.txt\")\n\tif err != nil || string(want) != Hello() {\n\t\tt.Fatalf(\"fixture %q, %v; Hello() = %q\", want, err, Hello())\n\t}\n}\n"
)

// Gate 9 verifies the code repository and keeps its cache in the session
// folder. A pass is bound to the checkout and commit it verified, so a
// commit that changes no source file, such as a test fixture or go.mod,
// is verified again rather than passing on an earlier result.
func TestGate9_CacheIsBoundToTheCheckout(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in a temporary module")
	}
	t.Setenv("GOWORK", "off")
	repo := newCodeRepo(t)
	repo.commit(t, "a fixture test", map[string]string{"greet/fixture_test.go": fixtureTest, "greet/testdata/greeting.txt": "hello"})
	session := newSessionDir(t, "")
	verify := func() (string, error) {
		ledger := &GateLedger{}
		err := validateCodeDeliverables(status.PhaseV2Build, session, inDir(repo.dir), ledger)
		return ledger.Stamp(), err
	}
	if stamp, err := verify(); err != nil || stamp != "code-verification=passed" {
		t.Fatalf("got %q, %v; want a pass", stamp, err)
	}
	if stamp, err := verify(); err != nil || stamp != "code-verification=passed (cached)" {
		t.Fatalf("got %q, %v; want the same commit to reuse the pass", stamp, err)
	}
	data, err := os.ReadFile(filepath.Join(session, ".wayfinder-cache", "code-verification", "gate9-verification.json"))
	if err != nil {
		t.Fatal(err)
	}
	if want := repo.dir + "@" + repo.run(t, "rev-parse", "HEAD") + " go"; !strings.Contains(string(data), `"checkout": "`+want+`"`) {
		t.Errorf("the cache entry does not name the checkout %s:\n%s", want, data)
	}

	repo.commit(t, "a new greeting", map[string]string{"greet/testdata/greeting.txt": "howdy"})
	_, err = verify()
	wantRejection(t, err, "Test Hygiene")
}

// Gate 9's input hash covers the code repository's build inputs, not the
// session folder's: with the cache in the session folder and the code
// elsewhere, a go.mod change in the code repository on the same commit must
// still make the next run verify again.
func TestGate9_HashCoversTheCodeRepositorysManifests(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in a temporary module")
	}
	t.Setenv("GOWORK", "off")
	repo := newCodeRepo(t)
	session := newSessionDir(t, "")
	verify := func() string {
		t.Helper()
		ledger := &GateLedger{}
		if err := validateCodeDeliverables(status.PhaseV2Build, session, inDir(repo.dir), ledger); err != nil {
			t.Fatalf("Gate 9 refused a passing module: %v", err)
		}
		return ledger.Stamp()
	}
	if stamp := verify(); stamp != "code-verification=passed" {
		t.Fatalf("first run = %q, want a fresh pass", stamp)
	}
	if stamp := verify(); stamp != "code-verification=passed (cached)" {
		t.Fatalf("second run = %q, want the unchanged tree to reuse the pass", stamp)
	}
	mustWrite(t, filepath.Join(repo.dir, "go.mod"), "module example.com/greet\n\n// changed after the pass\ngo 1.26\n")
	if stamp := verify(); stamp != "code-verification=passed" {
		t.Errorf("run after a go.mod change in the code repository = %q, want it verified again", stamp)
	}
}
