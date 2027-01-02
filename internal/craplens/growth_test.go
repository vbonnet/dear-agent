package craplens

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/leanovate/gopter"
	"github.com/leanovate/gopter/gen"
	"github.com/leanovate/gopter/prop"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

// branches is the body of a function with complexity n+1.
func branches(n int) string {
	return strings.Repeat("\tif x > 0 {\n\t\tx--\n\t}\n", n)
}

func funcWith(name string, n int) string {
	return fmt.Sprintf("func %s(x int) {\n%s}\n", name, branches(n))
}

// growthRepo commits base as p/a.go and returns its directory, with base as the
// branch "base" and HEAD on "work".
func growthRepo(t *testing.T, base string) string {
	t.Helper()
	dir := t.TempDir()
	gittest.Run(t, dir, "init", "-q", "-b", "base")
	gittest.Run(t, dir, "config", "user.email", "test@example.invalid")
	gittest.Run(t, dir, "config", "user.name", "Test")
	write(t, dir, "p/a.go", "package p\n\n"+base)
	commitAll(t, dir)
	gittest.Run(t, dir, "checkout", "-q", "-b", "work")
	return dir
}

func commitAll(t *testing.T, dir string) {
	t.Helper()
	gittest.Run(t, dir, "add", "-A")
	gittest.Run(t, dir, "commit", "-q", "-m", "change")
}

func findGrowth(t *testing.T, dir, head string) string {
	t.Helper()
	found, err := FindGrowth(context.Background(), dir, "base", head, 15)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, g := range found {
		out = append(out, fmt.Sprintf("%s:%d %s %d>%d", g.File, g.Line, g.Name, g.Before, g.After))
	}
	return strings.Join(out, "; ")
}

func TestFindGrowthReportsBodyOnlyGrowth(t *testing.T) {
	dir := growthRepo(t, funcWith("F", 14)+"\n"+funcWith("G", 3))
	write(t, dir, "p/a.go", "package p\n\n"+funcWith("F", 15)+"\n"+funcWith("G", 14))

	want := "p/a.go:3 F 15>16"
	if got := findGrowth(t, dir, ""); got != want {
		t.Errorf("uncommitted: got %q, want %q", got, want)
	}
	if got := findGrowth(t, dir, "HEAD"); got != "" {
		t.Errorf("HEAD before the commit: got %q, want nothing", got)
	}
	commitAll(t, dir)
	if got := findGrowth(t, dir, "HEAD"); got != want {
		t.Errorf("committed: got %q, want %q", got, want)
	}
}

// Work that landed on the base branch after this branch left it belongs to
// whoever landed it.
func TestFindGrowthComparesWithTheMergeBase(t *testing.T) {
	dir := growthRepo(t, funcWith("F", 17))
	write(t, dir, "p/b.go", "package p\n")
	commitAll(t, dir)
	gittest.Run(t, dir, "checkout", "-q", "base")
	write(t, dir, "p/a.go", "package p\n\n"+funcWith("F", 2))
	commitAll(t, dir)
	gittest.Run(t, dir, "checkout", "-q", "work")
	if got := findGrowth(t, dir, ""); got != "" {
		t.Errorf("got %q, want nothing", got)
	}
}

func TestFindGrowthFollowsRenamesAndSkipsTests(t *testing.T) {
	dir := growthRepo(t, funcWith("F", 16))
	gittest.Run(t, dir, "config", "diff.renames", "false") // a user may set this
	write(t, dir, "p/a_test.go", "package p\n\n"+funcWith("helper", 16))
	commitAll(t, dir)
	gittest.Run(t, dir, "branch", "-f", "base", "work")
	gittest.Run(t, dir, "mv", "p/a.go", "p/renamed.go")
	write(t, dir, "p/renamed.go", "package p\n\n"+funcWith("F", 17))
	write(t, dir, "p/a_test.go", "package p\n\n"+funcWith("helper", 17))
	commitAll(t, dir)
	if got, want := findGrowth(t, dir, "HEAD"), "p/renamed.go:3 F 17>18"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestFindGrowthFailsWhenItCannotCompare(t *testing.T) {
	dir := growthRepo(t, funcWith("F", 1))
	for _, base := range []string{"", "no-such-revision"} {
		if _, err := FindGrowth(context.Background(), dir, base, "", 15); err == nil {
			t.Errorf("base %q: got no error", base)
		}
	}
}

func TestGrowthBetweenHonorsWrittenExceptions(t *testing.T) {
	body := "(x int) {\n" + branches(20) + "}\n"
	for src, excused := range map[string]bool{
		"func F(x int) { //nolint:gocyclo // one case per state\n" + branches(20) + "}\n": true,
		"//nolint:gocyclo // one case per state\nfunc F" + body:                           true,
		"// F runs.\n//\n//nolint:gosec,gocyclo // one case per state\nfunc F" + body:     true,
		"//nolint:gosec // the path is fixed\nfunc F" + body:                              false,
		"// nolint the word, in prose about gocyclo\nfunc F" + body:                       false,
		"//nolint:gocyclo // for G\nvar G = 1\n\nfunc F" + body:                           false,
	} {
		got := growthBetween([]byte("package p\n\n"+funcWith("F", 10)), []byte("package p\n\n"+src), 15)
		if (len(got) == 0) != excused {
			t.Errorf("excused = %t, want %t, for:\n%s", len(got) == 0, excused, src[:min(len(src), 90)])
		}
	}
}

func TestGrowthBetweenTellsFunctionsApart(t *testing.T) {
	version := func(a, b, first, second, lit int) []byte {
		return []byte("package p\n\ntype A struct{}\ntype B struct{}\n" +
			strings.Replace(funcWith("Run", a), "func ", "func (A) ", 1) +
			strings.Replace(funcWith("Run", b), "func ", "func (*B) ", 1) +
			funcWith("_", first) + funcWith("_", second) +
			"var lit = " + strings.Replace(funcWith("", lit), "func ", "func", 1))
	}
	for name, tc := range map[string]struct {
		after []byte
		want  string
	}{
		"(*B).Run": {version(20, 21, 20, 20, 20), "(*B).Run"},
		"_#2":      {version(20, 20, 20, 21, 20), "_#2"},
		"lit":      {version(20, 20, 20, 20, 21), "lit"},
	} {
		got := growthBetween(version(20, 20, 20, 20, 20), tc.after, 15)
		if len(got) != 1 || got[0].Name != tc.want {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}

// The rule itself, over every pair of sizes near the limit: an edit is reported
// exactly when it raises a function's complexity and leaves it over the limit.
func TestGrowthBetweenProperty(t *testing.T) {
	params := gopter.DefaultTestParameters()
	params.MinSuccessfulTests = 500
	properties := gopter.NewProperties(params)
	size := gen.IntRange(0, 24)

	properties.Property("reports growth past the limit and nothing else", prop.ForAll(
		func(before, after, limit int) bool {
			got := growthBetween(
				[]byte("package p\n\n"+funcWith("F", before)),
				[]byte("package p\n\n"+funcWith("F", after)), limit)
			if after <= before || after+1 <= limit {
				return len(got) == 0
			}
			return len(got) == 1 && got[0].Before == before+1 && got[0].After == after+1
		}, size, size, gen.IntRange(1, 24)))

	properties.Property("splitting a function is never reported", prop.ForAll(
		func(total, moved int) bool {
			moved = min(moved, total)
			got := growthBetween(
				[]byte("package p\n\n"+funcWith("F", total)),
				[]byte("package p\n\n"+funcWith("F", total-moved)+funcWith("part", moved)), 15)
			return len(got) == 0
		}, size, size))

	properties.TestingRun(t)
}

func TestDefaultComplexityLimitMatchesGolangciConfig(t *testing.T) {
	config, err := os.ReadFile(filepath.Join(repoRoot(t), ".golangci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`min-complexity: (\d+)`).FindSubmatch(config)
	if m == nil || string(m[1]) != fmt.Sprint(DefaultComplexityLimit) {
		t.Errorf("DefaultComplexityLimit = %d, .golangci.yml has %q", DefaultComplexityLimit, m)
	}
}
