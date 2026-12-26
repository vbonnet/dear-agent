package validator

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// commitTest adds one test file to the fixed branch.
func (r fixRepo) commitTest(t *testing.T, file, source string) {
	t.Helper()
	r.commit(t, "add "+file, map[string]string{file: source})
}

// useTempDir points this process at a new temporary directory and returns it.
func useTempDir(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, dir)
	}
	return dir
}

func wantEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) > 0 {
		t.Errorf("left behind in %s: %v (%v)", dir, entries, err)
	}
}

func TestFailFirstProof_NeverReachesTheRepositoryAboveIt(t *testing.T) {
	repo := newFixRepo(t)
	repo.commit(t, "notes", map[string]string{"notes.txt": "saved", ".gitignore": "/tmp/\n"})
	repo.commitTest(t, "calc/git_test.go", `package calc

import (
	"os"
	"os/exec"
	"testing"
)

func TestPushes(t *testing.T) {
	_ = exec.Command("git", "push", "origin", "HEAD:refs/heads/leak").Run()
	TestAbsNegative(t)
}

// Without its own .git, the copy looks like a folder of the repository above.
func TestDeletesGit(t *testing.T) {
	if err := os.RemoveAll("../.git"); err != nil {
		t.Fatal(err)
	}
	_ = exec.Command("git", "checkout", "--force", "--detach", "HEAD").Run()
	TestAbsNegative(t)
}
`)
	repo.write(t, map[string]string{"notes.txt": "not saved yet"})
	scratch := useTempDir(t, filepath.Join(repo.dir, "tmp"))
	refs := repo.run(t, "for-each-ref")

	if err := repo.prove(t, "main", calcTest("TestPushes"), calcTest("TestDeletesGit")); err != nil {
		t.Errorf("rejected: %v", err)
	}
	if after := repo.run(t, "for-each-ref"); after != refs {
		t.Errorf("refs = %s\nwant %s", after, refs)
	}
	if head := repo.run(t, "rev-parse", "--symbolic-full-name", "HEAD"); head != "refs/heads/fix" {
		t.Errorf("HEAD = %s, want refs/heads/fix", head)
	}
	if notes, err := os.ReadFile(filepath.Join(repo.dir, "notes.txt")); err != nil || string(notes) != "not saved yet" {
		t.Errorf("uncommitted edit became %q (%v)", notes, err)
	}
	wantEmpty(t, scratch)
}

func TestFailFirstProof_RunsShareNothing(t *testing.T) {
	repo := newFixRepo(t)
	repo.commitTest(t, "calc/state_test.go", `package calc

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestFailsTheSecondTime(t *testing.T) {
	marker := filepath.Join(os.TempDir(), "ran-before")
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("ran before")
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTreeIsClean(t *testing.T) {
	if status, err := exec.Command("git", "status", "--porcelain").CombinedOutput(); err != nil || len(status) > 0 {
		t.Fatalf("%s (%v)", status, err)
	}
}

func TestLeavesReadOnlyFiles(t *testing.T) {
	for _, parent := range []string{".", os.TempDir()} {
		dir := filepath.Join(parent, "locked", "inner")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o400); err != nil {
			t.Fatal(err)
		}
		for _, locked := range []string{dir, filepath.Dir(dir)} {
			if err := os.Chmod(locked, 0o500); err != nil {
				t.Fatal(err)
			}
		}
	}
	TestAbsNegative(t)
}
`)
	for _, tt := range []struct{ test, reason string }{
		{test: "TestFailsTheSecondTime", reason: "also passes without the fix"},
		{test: "TestTreeIsClean", reason: "also passes without the fix"},
		{test: "TestLeavesReadOnlyFiles"},
	} {
		t.Run(tt.test, func(t *testing.T) {
			scratch := useTempDir(t, t.TempDir())
			err := repo.prove(t, "main", calcTest(tt.test))
			wantEmpty(t, scratch)
			if tt.reason != "" {
				wantRejection(t, err, tt.reason)
			} else if err != nil {
				t.Errorf("rejected: %v", err)
			}
		})
	}
}

func TestFailFirstProof_StoppingLeavesNothingRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stopping go test does not reach the test binary on Windows")
	}
	repo := newFixRepo(t)
	repo.commitTest(t, "calc/beat_test.go", `package calc

import (
	"os"
	"testing"
	"time"
)

func TestBeats(t *testing.T) {
	file, err := os.Create(os.Getenv("FAIL_FIRST_HEARTBEAT"))
	if err != nil {
		t.Fatal(err)
	}
	for range 3000 {
		_, _ = file.WriteString(".")
		time.Sleep(10 * time.Millisecond)
	}
}
`)
	heartbeat := filepath.Join(t.TempDir(), "heartbeat")
	t.Setenv("FAIL_FIRST_HEARTBEAT", heartbeat)
	scratch := useTempDir(t, t.TempDir())
	beats := func() int {
		data, _ := os.ReadFile(heartbeat) // missing until the test binary starts
		return len(data)
	}

	ctx, stop := context.WithTimeout(t.Context(), 2*time.Minute)
	defer stop()
	go func() {
		for beats() == 0 && ctx.Err() == nil {
			time.Sleep(10 * time.Millisecond)
		}
		stop()
	}()
	prover := failFirstProver{testTimeout: time.Hour, runTimeout: time.Hour}
	if err := prover.prove(ctx, repo.dir, "main", []failFirstTest{calcTest("TestBeats")}); err == nil {
		t.Error("a stopped proof was accepted")
	}
	before := beats()
	if before == 0 {
		t.Fatal("the test binary never started")
	}
	time.Sleep(200 * time.Millisecond)
	if after := beats(); after != before {
		t.Error("the test binary is still running")
	}
	wantEmpty(t, scratch)
}

func TestFailFirstProof_ReadsPackageVerdicts(t *testing.T) {
	const testMain = "package calc\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) {\n\tcode := m.Run()\n\tif %s {\n\t\tcode = 1\n\t}\n\tos.Exit(code)\n}\n"
	leaksWithoutFix := strings.Replace(testMain, "%s", "Abs(-2) != 2", 1)
	alwaysLeaks := strings.Replace(testMain, "%s", "true", 1)
	inside := "package calc\n\nimport \"testing\"\n\nfunc TestTwin(t *testing.T) {\n\tif Abs(-2) != 2 {\n\t\tt.Fatal(\"wrong\")\n\t}\n}\n"
	brokenInside := "package calc\n\nimport \"testing\"\n\nfunc TestTwin(t *testing.T) { t.Fatal(\"broken\") }\n"
	outside := "package calc_test\n\nimport \"testing\"\n\nfunc TestTwin(t *testing.T) {}\n"
	parent := "package calc\n\nimport \"testing\"\n\nfunc TestParent(t *testing.T) {\n\tt.Run(\"child\", func(t *testing.T) {})\n\tTestAbsNegative(t)\n}\n"
	tests := []struct {
		name, test, reason string // empty reason means the proof holds
		files              map[string]string
	}{
		{name: "leak check fails without the fix", test: "TestAbsPositive", files: map[string]string{"calc/main_test.go": leaksWithoutFix}},
		{name: "leak check always fails", test: "TestAbsNegative", files: map[string]string{"calc/main_test.go": alwaysLeaks}, reason: "passes, but its package then fails on HEAD"},
		{name: "one of two namesakes shows the bug", test: "TestTwin", files: map[string]string{"calc/in_test.go": inside, "calc/out_test.go": outside}},
		{name: "one of two namesakes is broken", test: "TestTwin", files: map[string]string{"calc/in_test.go": brokenInside, "calc/out_test.go": outside}, reason: "fails on HEAD"},
		{name: "only the test around it fails", test: "TestParent/child", files: map[string]string{"calc/parent_test.go": parent}, reason: "passes inside a test that fails without the fix"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := newFixRepo(t)
			repo.commit(t, tt.name, tt.files)
			err := repo.prove(t, "main", calcTest(tt.test))
			if tt.reason != "" {
				wantRejection(t, err, tt.reason)
			} else if err != nil {
				t.Fatalf("rejected: %v", err)
			}
		})
	}
}

func TestFailFirstProof_ReadsTheDeclaredRepositoryOnly(t *testing.T) {
	repo := newFixRepo(t)
	index := filepath.Join(repo.dir, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	// Same content, new time: a plain git status would refresh the index.
	if err := os.Chtimes(filepath.Join(repo.dir, "calc", "calc.go"), time.Time{}, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := repo.prove(t, "main", calcTest("TestAbsNegative")); err != nil {
		t.Fatal(err)
	}
	if after, err := os.ReadFile(index); err != nil || !bytes.Equal(after, before) {
		t.Errorf("index was rewritten (%v)", err)
	}

	extra := map[string]string{"calc/extra.go": "package calc\n"}
	other := newFixRepo(t)
	other.commit(t, "extra", extra)
	repo.write(t, extra)
	// In that repository extra.go is committed. In the declared one it is not.
	t.Setenv("GIT_DIR", filepath.Join(other.dir, ".git"))
	wantRejection(t, repo.prove(t, "main", calcTest("TestAbsNegative")), "uncommitted Go changes: calc/extra.go")
}

func TestFailFirstProof_ShowsWhyTheBaseFailed(t *testing.T) {
	repo := newFixRepo(t)
	path := filepath.Join(t.TempDir(), "stderr")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = file
	err = repo.prove(t, "main", calcTest("TestAbsNegative"))
	os.Stderr = stderr
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if printed, err := os.ReadFile(path); err != nil || !strings.Contains(string(printed), "Abs(-2) != 2") {
		t.Errorf("printed %q (%v), want the failure on the base", printed, err)
	}
}

// A go.work file that the environment names belongs to the user's checkout, and
// the copy is not one of its modules.
func TestFailFirstProof_IgnoresAnInheritedWorkspace(t *testing.T) {
	repo := newFixRepo(t)
	workspace := filepath.Join(t.TempDir(), "go.work")
	if err := os.WriteFile(workspace, []byte("go 1.26\n\nuse "+repo.dir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", workspace)
	if err := repo.prove(t, "main", calcTest("TestAbsNegative")); err != nil {
		t.Errorf("rejected: %v", err)
	}
}

// A test caught in a loop can print until its time is up.
func TestGoTestLog_KeepsLittleOfALongOutput(t *testing.T) {
	log := &goTestLog{name: "TestLoops", events: goTestEvents{own: map[string]bool{}}}
	write := func(text string) {
		// Pipes hand over pieces that don't end where lines do.
		for piece := range slices.Chunk([]byte(text), 1000) {
			if n, err := log.Write(piece); n != len(piece) || err != nil {
				t.Fatalf("Write = %d, %v", n, err)
			}
		}
	}
	write("not from go test\n" + `{"Action":"run","Test":"TestLoops"}` + "\n" + `{"Action":"output","Test":"TestLoops","Output":"first\n"}` + "\n")
	noise := strings.Repeat(`{"Action":"output","Test":"TestLoops","Output":"retrying\n"}`+"\n", 1000)
	for range 200 {
		write(noise)
	}
	write(strings.Repeat("x", 3*maxFailFirstLine) + "\n")
	write(`{"Action":"output","Test":"TestLoops","Output":"last\n"}` + "\n" + `{"Action":"fail","Test":"TestLoops"}`)

	run := log.result()
	if run.outcome != testFailed {
		t.Errorf("outcome = %v, want failed", run.outcome)
	}
	if !strings.HasPrefix(run.output, "not from go test\nfirst\nretrying") || !strings.HasSuffix(run.output, "last") || !strings.Contains(run.output, "\n…\n") {
		t.Errorf("output = %.60q … %q", run.output, run.output[max(0, len(run.output)-60):])
	}
	if kept := cap(log.line) + cap(log.text.start) + cap(log.text.end); len(run.output) > maxFailFirstOutput+10 || kept > 4*maxFailFirstLine {
		t.Errorf("shows %d bytes and keeps %d", len(run.output), kept)
	}
}
