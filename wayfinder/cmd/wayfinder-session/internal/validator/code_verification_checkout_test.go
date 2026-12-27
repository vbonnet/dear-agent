package validator

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

// These tests cover what a cached Gate 9 pass stands for. The input hash
// covers source files and manifests only; the commit pins the rest, such as
// fixtures, but only when the worktree holds them as committed, and a pass
// verified one directory, not every directory of that commit.

const fixtureCheck = "package greet\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestFixture(t *testing.T) {\n\tif got, err := os.ReadFile(\"testdata/want.txt\"); err != nil || string(got) != \"hello\" {\n\t\tt.Fatalf(\"fixture %q, %v\", got, err)\n\t}\n}\n"

// newFixtureRepo is a committed Go module whose packages a and b hold the same
// source, each reading its own testdata/want.txt.
func newFixtureRepo(t *testing.T, fixtures map[string]string) fixRepo {
	t.Helper()
	r := fixRepo{dir: canonicalTempDir(t), git: gittest.New(t)}
	r.run(t, "init", "--quiet")
	r.git.HardenRepo(t, r.dir)
	files := map[string]string{"go.mod": "module example.com/greet\n\ngo 1.26\n"}
	for pkg, want := range fixtures {
		files[pkg+"/greet.go"] = "package greet\n"
		files[pkg+"/greet_test.go"] = fixtureCheck
		files[pkg+"/testdata/want.txt"] = want
	}
	r.commit(t, "start", files)
	return r
}

func gate9Stamp(t *testing.T, session, codeDir string) (string, error) {
	t.Helper()
	ledger := &GateLedger{}
	err := validateCodeDeliverables(status.PhaseV2Build, session, inDir(codeDir), ledger)
	return ledger.Stamp(), err
}

// A pass in one directory does not stand for another directory of the same
// commit whose source files hash the same.
func TestGate9_CacheIsBoundToTheDirectory(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in a temporary module")
	}
	t.Setenv("GOWORK", "off")
	repo := newFixtureRepo(t, map[string]string{"a": "hello", "b": "howdy"})
	session := newSessionDir(t, "")
	if stamp, err := gate9Stamp(t, session, filepath.Join(repo.dir, "a")); err != nil || stamp != "code-verification=passed" {
		t.Fatalf("a: got %q, %v; want a pass", stamp, err)
	}
	_, err := gate9Stamp(t, session, filepath.Join(repo.dir, "b"))
	wantRejection(t, err, "Test Hygiene")
}

// An uncommitted change to a file the build reads means the commit no longer
// says what was built, so the pass is neither reused nor stored.
func TestGate9_DirtyCheckoutIsNotCached(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in a temporary module")
	}
	t.Setenv("GOWORK", "off")
	repo := newFixtureRepo(t, map[string]string{"a": "hello"})
	session := newSessionDir(t, "")
	dir := filepath.Join(repo.dir, "a")
	if stamp, err := gate9Stamp(t, session, dir); err != nil || stamp != "code-verification=passed" {
		t.Fatalf("got %q, %v; want a pass", stamp, err)
	}
	t.Run("reuse", func(t *testing.T) {
		mustWrite(t, filepath.Join(dir, "testdata", "want.txt"), "howdy")
		defer repo.run(t, "checkout", "--", "a/testdata/want.txt")
		_, err := gate9Stamp(t, session, dir)
		wantRejection(t, err, "Test Hygiene")
	})
	t.Run("store", func(t *testing.T) {
		fresh := newSessionDir(t, "")
		mustWrite(t, filepath.Join(dir, "testdata", "extra.txt"), "uncommitted")
		if stamp, err := gate9Stamp(t, fresh, dir); err != nil || stamp != "code-verification=passed" {
			t.Fatalf("got %q, %v; want a pass", stamp, err)
		}
		if err := os.Remove(filepath.Join(dir, "testdata", "extra.txt")); err != nil {
			t.Fatal(err)
		}
		if stamp, err := gate9Stamp(t, fresh, dir); err != nil || stamp != "code-verification=passed" {
			t.Errorf("got %q, %v; want the pass on a dirty checkout verified again, not reused", stamp, err)
		}
	})
}

// A checkout that changes while the commands run was not built in one state,
// so the pass is not stored.
func TestGate9_CheckoutChangedDuringTheRunIsNotCached(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go build and go test in a temporary module")
	}
	t.Setenv("GOWORK", "off")
	repo := newFixtureRepo(t, map[string]string{"a": "hello"})
	writes := "package greet\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestWrites(t *testing.T) {\n\tif err := os.WriteFile(\"testdata/run.log\", []byte(\"ran\"), 0o600); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n"
	repo.commit(t, "a test that leaves a file", map[string]string{"a/writes_test.go": writes})
	session := newSessionDir(t, "")
	dir := filepath.Join(repo.dir, "a")
	if stamp, err := gate9Stamp(t, session, dir); err != nil || stamp != "code-verification=passed" {
		t.Fatalf("got %q, %v; want a pass", stamp, err)
	}
	if err := os.Remove(filepath.Join(dir, "testdata", "run.log")); err != nil {
		t.Fatal(err)
	}
	if stamp, err := gate9Stamp(t, session, dir); err != nil || stamp != "code-verification=passed" {
		t.Errorf("got %q, %v; want the run that changed the checkout verified again, not reused", stamp, err)
	}
}
