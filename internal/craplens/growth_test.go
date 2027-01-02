package craplens

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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

// Checked against golangci-lint 2.14, which makes the same of each comment.
func TestGrowthBetweenHonorsWrittenExceptions(t *testing.T) {
	const why = "//nolint:gocyclo // one case per state\n"
	body := "(x int) {\n" + branches(20) + "}"
	for src, excused := range map[string]bool{
		"func F(x int) { " + why + branches(20) + "}":         true,
		why + "func F" + body:                                 true,
		"// F runs.\n//\n" + why + "func F" + body:            true,
		"//nolint:gosec,gocyclo // both apply\nfunc F" + body: true,
		"//nolint:gosec // the path is fixed\nfunc F" + body:  false,
		"// nolint the word, in prose\nfunc F" + body:         true,
		why + "\nfunc F" + body:                               false,
		"var G = 1 " + why + "func F" + body:                  false,
		why + "var F = func" + body:                           true,
		why + "var (\n\tF = func" + body + "\n)":              true,
		"var (\n\t" + why + "\tF = func" + body + "\n)":       true,
		"var ( " + why + "\n\tF = func" + body + "\n)":        false,
	} {
		base := funcWith("F", 10)
		if strings.Contains(src, "F = func") {
			base = "var F = func(x int) {\n" + branches(10) + "}\n"
		}
		got := growthBetween([]byte("package p\n\n"+base), []byte("package p\n\n"+src+"\n"), 15)
		if (len(got) == 0) != excused {
			t.Errorf("excused = %t, want %t, for:\n%s", len(got) == 0, excused, src[:min(len(src), 90)])
		}
	}
}

func TestGrowthBetweenTellsFunctionsApart(t *testing.T) {
	version := func(a, b, lit int) []byte {
		return []byte("package p\n\ntype A struct{}\ntype B struct{}\n" +
			strings.Replace(funcWith("Run", a), "func ", "func (A) ", 1) +
			strings.Replace(funcWith("Run", b), "func ", "func (*B) ", 1) +
			"var lit = " + strings.Replace(funcWith("", lit), "func ", "func", 1))
	}
	for want, after := range map[string][]byte{
		"(A).Run": version(21, 20, 20), "(*B).Run": version(20, 21, 20), "lit": version(20, 20, 21),
	} {
		got := growthBetween(version(20, 20, 20), after, 15)
		if len(got) != 1 || got[0].Name != want || got[0].Before != 21 || got[0].After != 22 {
			t.Errorf("%s: got %+v", want, got)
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

	// A file can have several init functions, in any order.
	inits := gen.SliceOf(size)
	source := func(sizes []int) []byte {
		src := []byte("package p\n\n")
		for _, n := range sizes {
			src = append(src, "func init() {\n\tx := 9\n"+branches(n)+"}\n"...)
		}
		return src
	}
	properties.Property("adding, removing, or moving an init never blames the others", prop.ForAll(
		func(kept, added, removed []int, seed int64) bool {
			added = slices.DeleteFunc(added, func(n int) bool { return n >= 15 }) // gocyclo reports those
			before, after := slices.Concat(kept, removed), slices.Concat(added, kept)
			rand.New(rand.NewSource(seed)).Shuffle(len(after), func(i, j int) { after[i], after[j] = after[j], after[i] })
			return len(growthBetween(source(before), source(after), 15)) == 0
		}, inits, inits, inits, gen.Int64()))
	properties.Property("an init that grows past the limit is reported", prop.ForAll(
		func(others []int, at, before, more int) bool {
			at = min(at, len(others))
			after := before + more
			got := growthBetween(
				source(slices.Insert(slices.Clone(others), at, before)),
				source(slices.Insert(slices.Clone(others), at, after)), 15)
			return (len(got) > 0) == (after+1 > 15)
		}, inits, gen.IntRange(0, 5), size, gen.IntRange(1, 9)))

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
