package validator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

const (
	buggyAbs = "package calc\n\nfunc Abs(n int) int { return n }\n"
	fixedAbs = "package calc\n\nfunc Abs(n int) int {\n\tif n < 0 {\n\t\treturn -n\n\t}\n\treturn n\n}\n"

	absTests = `package calc

import (
	"os"
	"testing"
	"time"
)

func TestAbsNegative(t *testing.T) {
	if Abs(-2) != 2 {
		t.Fatal("Abs(-2) != 2")
	}
}

func TestAbsPositive(t *testing.T) {
	if Abs(2) != 2 {
		t.Fatal("Abs(2) != 2")
	}
}

func TestAbsTable(t *testing.T) {
	t.Run("minus [one]", func(t *testing.T) {
		if Abs(-1) != 1 {
			t.Fatal("Abs(-1) != 1")
		}
	})
	t.Run("one", func(t *testing.T) {})
}

func TestSkippedWithoutFix(t *testing.T) {
	if Abs(-2) != 2 {
		t.Skip("skipped without the fix")
	}
}

func TestAlwaysSkipped(t *testing.T) { t.Skip("needs hardware") }

func TestAlwaysFails(t *testing.T) { t.Fatal("broken test") }

func TestHangsWithoutFix(t *testing.T) {
	if Abs(-2) != 2 {
		time.Sleep(time.Hour)
	}
}

func TestExitsWithoutFix(t *testing.T) {
	if Abs(-2) != 2 {
		os.Exit(3)
	}
}
`
)

// fixRepo is a Git worktree whose main branch has a bug and whose checked-out
// branch fixes it and adds the tests in absTests.
type fixRepo struct {
	dir string
	git *gittest.Sandbox
}

func newFixRepo(t *testing.T) fixRepo {
	t.Helper()
	r := fixRepo{dir: canonicalTempDir(t), git: gittest.New(t)}
	r.run(t, "init", "--quiet")
	r.git.HardenRepo(t, r.dir)
	r.commit(t, "bug", map[string]string{
		"go.mod":       "module example.com/calc\n\ngo 1.26\n",
		"calc/calc.go": buggyAbs,
		// A helper that HEAD moves to another test file. Left on the base, it
		// would be declared twice and nothing would build.
		"calc/old_test.go": "package calc\n\nfunc helper() {}\n",
	})
	r.run(t, "checkout", "--quiet", "-b", "fix")
	if err := os.Remove(filepath.Join(r.dir, "calc", "old_test.go")); err != nil {
		t.Fatal(err)
	}
	r.commit(t, "fix", map[string]string{
		"calc/calc.go":      fixedAbs,
		"calc/abs_test.go":  absTests,
		"calc/util_test.go": "package calc\n\nfunc helper() {}\n",
	})
	return r
}

func (r fixRepo) run(t *testing.T, args ...string) string {
	t.Helper()
	output, err := r.git.Command(r.dir, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

func (r fixRepo) write(t *testing.T, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(r.dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func (r fixRepo) commit(t *testing.T, message string, files map[string]string) {
	t.Helper()
	r.write(t, files)
	r.run(t, "add", "--all")
	r.run(t, "commit", "--quiet", "-m", message)
}

func (r fixRepo) prove(t *testing.T, base string, tests ...failFirstTest) error {
	t.Helper()
	prover := failFirstProver{testTimeout: 3 * time.Second, runTimeout: 2 * time.Minute}
	return prover.prove(context.Background(), r.dir, base, tests)
}

func calcTest(name string) failFirstTest { return failFirstTest{pkg: "./calc", name: name} }

func wantRejection(t *testing.T, err error, reason string) {
	t.Helper()
	if err == nil {
		t.Fatalf("accepted, want rejection containing %q", reason)
	}
	if !strings.Contains(err.Error(), reason) {
		t.Fatalf("error = %v\nwant it to contain %q", err, reason)
	}
}

func TestFailFirstProof_ClassifiesRealRuns(t *testing.T) {
	repo := newFixRepo(t)
	tests := []struct {
		name, test, reason string // empty reason means the proof holds
	}{
		{name: "fails then passes", test: "TestAbsNegative"},
		{name: "subtest fails then passes", test: "TestAbsTable/minus_[one]"},
		{name: "hangs then passes", test: "TestHangsWithoutFix"},
		{name: "exits the binary then passes", test: "TestExitsWithoutFix"},
		{name: "passes on both", test: "TestAbsPositive", reason: "also passes without the fix"},
		{name: "subtest passes on both", test: "TestAbsTable/one", reason: "also passes without the fix"},
		{name: "skipped on base", test: "TestSkippedWithoutFix", reason: "is skipped without the fix"},
		{name: "skipped on head", test: "TestAlwaysSkipped", reason: "is skipped on HEAD"},
		{name: "fails on both", test: "TestAlwaysFails", reason: "fails on HEAD"},
		{name: "prefix of a real name", test: "TestAbs", reason: "did not run on HEAD"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := repo.prove(t, "main", calcTest(tt.test))
			if tt.reason == "" {
				if err != nil {
					t.Fatalf("rejected: %v", err)
				}
				return
			}
			wantRejection(t, err, tt.reason)
		})
	}
	t.Run("one weak test among good ones", func(t *testing.T) {
		wantRejection(t, repo.prove(t, "main", calcTest("TestAbsNegative"), calcTest("TestAbsPositive")), "./calc TestAbsPositive also passes")
	})
}

func TestFailFirstProof_BuildFailureIsNotAFailingTest(t *testing.T) {
	repo := newFixRepo(t)
	repo.commit(t, "new API", map[string]string{
		"calc/min.go":      "package calc\n\nfunc Min(a, b int) int { return min(a, b) }\n",
		"calc/min_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestMin(t *testing.T) {\n\tif Min(1, 2) != 1 {\n\t\tt.Fatal()\n\t}\n}\n",
	})
	wantRejection(t, repo.prove(t, "main", calcTest("TestMin")), "does not build without the fix")
	// The rest of the package is another matter: TestMin now stops every test
	// there from building on the base, and this one still shows its bug.
	if err := repo.prove(t, "main", calcTest("TestAbsNegative"), calcTest("TestAbsTable/minus_[one]")); err != nil {
		t.Errorf("rejected because of another test file: %v", err)
	}
	wantRejection(t, repo.prove(t, "main", calcTest("TestAbsPositive")), "also passes without the fix")
	wantRejection(t, repo.prove(t, "main", failFirstTest{pkg: "./nope", name: "TestMin"}), "does not build on HEAD")
}

func TestFailFirstProof_UsesHeadTestdataOnTheBase(t *testing.T) {
	repo := newFixRepo(t)
	repo.commit(t, "fixture", map[string]string{
		"calc/testdata/in.txt": "-2",
		"calc/data_test.go": `package calc

import (
	"os"
	"strconv"
	"testing"
)

func TestAbsFixture(t *testing.T) {
	data, err := os.ReadFile("testdata/in.txt")
	if err != nil {
		t.Skip("no fixture")
	}
	if n, _ := strconv.Atoi(string(data)); Abs(n) != 2 {
		t.Fatal("wrong")
	}
}
`,
	})
	if err := repo.prove(t, "main", calcTest("TestAbsFixture")); err != nil {
		t.Fatal(err)
	}
}

func TestFailFirstProof_Base(t *testing.T) {
	repo := newFixRepo(t)
	parent := repo.run(t, "rev-parse", "HEAD~1")
	good := calcTest("TestAbsNegative")

	wantRejection(t, repo.prove(t, "", good), "cannot find the base (tried origin/HEAD, origin/main, origin/master)")
	wantRejection(t, repo.prove(t, "missing", good), "cannot find the base (tried missing)")
	repo.run(t, "update-ref", "refs/remotes/origin/main", "main")
	if err := repo.prove(t, "", good); err != nil {
		t.Errorf("default base rejected: %v", err)
	}
	// After the merge the base branch holds the fix, so the default no longer
	// separates the two sides and the author has to name the commit before it.
	repo.run(t, "update-ref", "refs/remotes/origin/main", "HEAD")
	wantRejection(t, repo.prove(t, "", good), "origin/main already contains HEAD")
	if err := repo.prove(t, parent, good); err != nil {
		t.Errorf("explicit commit rejected: %v", err)
	}
	repo.run(t, "checkout", "--quiet", "--orphan", "unrelated")
	repo.commit(t, "unrelated", nil)
	wantRejection(t, repo.prove(t, "main", good), "no common history")
}

func TestFailFirstProof_LeavesTheRepositoryAlone(t *testing.T) {
	repo := newFixRepo(t)
	linked := fixRepo{dir: filepath.Join(t.TempDir(), "linked"), git: repo.git}
	repo.run(t, "worktree", "add", "--quiet", "--detach", linked.dir, "fix")
	linked.write(t, map[string]string{"notes.txt": "uncommitted, and not Go"})
	snapshot := func() string {
		return linked.run(t, "status", "--porcelain=v1", "--untracked-files=all") + repo.run(t, "worktree", "list") +
			repo.run(t, "for-each-ref") + linked.run(t, "rev-parse", "HEAD")
	}
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	// A Git hook exports these. They must not redirect the scratch checkouts.
	t.Setenv("GIT_DIR", linked.run(t, "rev-parse", "--absolute-git-dir"))
	t.Setenv("GIT_WORK_TREE", linked.dir)
	before := snapshot()

	if err := linked.prove(t, "main", calcTest("TestAbsNegative")); err != nil {
		t.Fatal(err)
	}
	wantRejection(t, linked.prove(t, "main", calcTest("TestAbsPositive")), "also passes")
	if after := snapshot(); after != before {
		t.Errorf("repository changed:\n%s\nwant:\n%s", after, before)
	}
	if left, err := filepath.Glob(filepath.Join(scratch, "wf-proof-*")); err != nil || len(left) > 0 {
		t.Errorf("scratch copies left behind: %v (%v)", left, err)
	}
}

func TestFailFirstProof_NeedsCommittedGoInAModule(t *testing.T) {
	repo := newFixRepo(t)
	repo.write(t, map[string]string{"calc/extra.go": "package calc\n"})
	wantRejection(t, repo.prove(t, "main", calcTest("TestAbsNegative")), "uncommitted Go changes: calc/extra.go")

	sub := fixRepo{dir: filepath.Join(repo.dir, "calc"), git: repo.git}
	repo.run(t, "clean", "-fdq")
	if err := sub.prove(t, "main", failFirstTest{pkg: ".", name: "TestAbsNegative"}); err != nil {
		t.Errorf("subdirectory of a module rejected: %v", err)
	}
	repo.run(t, "rm", "--quiet", "go.mod")
	repo.commit(t, "not Go", nil)
	wantRejection(t, repo.prove(t, "main", calcTest("TestAbsNegative")), "is not in a Go module")
	wantRejection(t, fixRepo{dir: t.TempDir()}.prove(t, "main", calcTest("TestAbsNegative")), "needs a Git worktree")
}

func TestFailFirstProof_GivesUpOnTheGoCommand(t *testing.T) {
	repo := newFixRepo(t)
	prover := failFirstProver{testTimeout: time.Hour, runTimeout: time.Millisecond}
	wantRejection(t, prover.prove(context.Background(), repo.dir, "main", []failFirstTest{calcTest("TestAbsNegative")}), "did not finish in time on HEAD")
}

func writeBuildEvidence(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "BUILD-evidence.md"), []byte("# BUILD evidence\n\n"+content), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func bugfix() *status.StatusV2 { return &status.StatusV2{ProjectType: status.ProjectTypeBugfix} }

func TestFailFirstGate_AppliesToBugfixBuildOnly(t *testing.T) {
	dir := writeBuildEvidence(t, "All tests pass.\n")
	wantRejection(t, validateFailFirstProof(dir, "BUILD", bugfix(), nil), "no Fail-first proof section")
	if err := validateFailFirstProof(dir, "RETRO", bugfix(), nil); err != nil {
		t.Errorf("RETRO rejected: %v", err)
	}
	for _, projectType := range status.ValidProjectTypes() {
		if projectType == status.ProjectTypeBugfix {
			continue
		}
		if err := validateFailFirstProof(dir, "BUILD", &status.StatusV2{ProjectType: projectType}, nil); err != nil {
			t.Errorf("%s rejected: %v", projectType, err)
		}
	}
}

func TestFailFirstGate_RunsTheDeclaredProof(t *testing.T) {
	repo := newFixRepo(t)
	declared := "## Fail-first proof\n\n- **Repo:** `" + repo.dir + "`\n- Base: `main`\n- Test: `./calc` `TestAbsNegative`\n- Test: ./calc TestAbsTable/minus_[one]\n\n## Notes\n\n- Test: ./calc TestAbsPositive\n"
	ledger := &GateLedger{}
	if err := validateFailFirstProof(writeBuildEvidence(t, declared), "BUILD", bugfix(), ledger); err != nil {
		t.Errorf("declared repo rejected: %v", err)
	}
	if got := ledger.Stamp(); got != "fail-first=passed" {
		t.Errorf("recorded %q for a proof that held", got)
	}
	fromStatus := bugfix()
	fromStatus.Repository = repo.dir
	weak := writeBuildEvidence(t, "## Fail-first proof\n\n- Base: main\n- Test: ./calc TestAbsPositive\n")
	wantRejection(t, validateFailFirstProof(weak, "BUILD", fromStatus, nil), "also passes without the fix")
	fromStatus.Repository = "vbonnet/dear-agent"
	wantRejection(t, validateFailFirstProof(weak, "BUILD", fromStatus, nil), "needs a Git worktree")
}

func TestFailFirstGate_Declaration(t *testing.T) {
	const heading = "## Fail-first proof\n\n"
	tests := []struct{ name, section, reason string }{
		{name: "waived", section: heading + "- Waived: the bug is in a workflow file that no Go test can load\n"},
		{name: "thin waiver", section: heading + "- Waived: hard to test\n", reason: "waiver is too thin (3 words < 8)"},
		{name: "waiver beside a test", section: heading + "- Test: ./a TestB\n- Waived: one two three four five six seven eight\n", reason: "both names a test and waives"},
		{name: "claim without a test", section: heading + "The test failed before the fix and passes now.\n", reason: "names no test"},
		{name: "commented-out waiver", section: heading + "<!--\n- Waived: one two three four five six seven eight\n-->\n", reason: "names no test"},
		{name: "example in a code block", section: "```\n" + heading + "- Waived: one two three four five six seven eight\n```\n", reason: "no Fail-first proof section"},
		{name: "repo is missing", section: heading + "- Repo: ./nowhere\n- Test: ./a TestB\n", reason: `Repo "./nowhere" is not a directory`},
		{name: "repo is a flag", section: heading + "- Repo: -C/tmp\n- Test: ./a TestB\n", reason: `Repo "-C/tmp" starts with a dash`},
		{name: "base is a flag", section: heading + "- Base: --upload-pack=x\n- Test: ./a TestB\n", reason: "is not a branch or commit"},
		{name: "package is a flag", section: heading + "- Test: -exec=sh TestB\n", reason: "is not one ./package and one TestName"},
		{name: "package leaves the repo", section: heading + "- Test: ./../other TestB\n", reason: "is not one ./package and one TestName"},
		{name: "package pattern", section: heading + "- Test: ./... TestB\n", reason: "is not one ./package and one TestName"},
		{name: "package pattern with a prefix", section: heading + "- Test: ./a... TestB\n", reason: "is not one ./package and one TestName"},
		{name: "test pattern", section: heading + "- Test: ./a Test.*\n", reason: "is not one ./package and one TestName"},
		{name: "extra argument", section: heading + "- Test: ./a TestB -exec=sh\n", reason: "is not one ./package and one TestName"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ledger := &GateLedger{}
			err := validateFailFirstProof(writeBuildEvidence(t, tt.section), "BUILD", bugfix(), ledger)
			if tt.reason != "" {
				wantRejection(t, err, tt.reason)
				return
			}
			if err != nil {
				t.Fatalf("rejected: %v", err)
			}
			if got := ledger.Stamp(); got != "none; fail-first=skipped (waived: the bug is in a workflow file that no Go test can load)" {
				t.Errorf("recorded %q for a waiver", got)
			}
		})
	}
}
