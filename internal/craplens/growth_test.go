package craplens

import (
	"context"
	"fmt"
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

func TestFindGrowthSeesNewAndMovedFunctions(t *testing.T) {
	dir := growthRepo(t, funcWith("F", 16))
	write(t, dir, "p/b.go", "package p\n\n"+funcWith("G", 16)+funcWith("small", 9))
	write(t, dir, "old/c.go", "package q\n\n"+funcWith("K", 16))
	commitAll(t, dir)
	gittest.Run(t, dir, "branch", "-f", "base", "work")

	gittest.Run(t, dir, "rm", "-q", "p/a.go")
	write(t, dir, "p/b.go", "package p\n\n"+funcWith("F", 16)+funcWith("small", 9)) // F from a.go, deleted
	write(t, dir, "p/moved.go", "package p\n\n"+funcWith("G", 16))                  // G from b.go
	write(t, dir, "p/new.go", "package p\n\n"+funcWith("H", 16))
	if err := os.Mkdir(filepath.Join(dir, "new"), 0o750); err != nil {
		t.Fatal(err)
	}
	gittest.Run(t, dir, "mv", "old/c.go", "new/c.go") // the package moved, with K

	const want = "p/new.go:3 H 0>17"
	if got := findGrowth(t, dir, ""); got != want {
		t.Errorf("before git add: got %q, want %q", got, want)
	}
	commitAll(t, dir)
	if got := findGrowth(t, dir, "HEAD"); got != want {
		t.Errorf("committed: got %q, want %q", got, want)
	}
	// The same change, seen from a directory inside the repository.
	if got := findGrowth(t, filepath.Join(dir, "p"), ""); got != want {
		t.Errorf("from a subdirectory: got %q, want %q", got, want)
	}
}

// Git lists a file that left the index but stayed on disk twice: removed, and
// untracked. That's still one file.
func TestFindGrowthCountsAFileThatLeftTheIndexOnce(t *testing.T) {
	dir := growthRepo(t, funcWith("F", 16))
	gittest.Run(t, dir, "rm", "-q", "--cached", "p/a.go")
	if got := findGrowth(t, dir, ""); got != "" {
		t.Errorf("unchanged: got %q, want nothing", got)
	}
	write(t, dir, "p/a.go", "package p\n\n"+funcWith("F", 17))
	if got, want := findGrowth(t, dir, ""), "p/a.go:3 F 17>18"; got != want {
		t.Errorf("edited: got %q, want %q", got, want)
	}
}

func TestFindGrowthFailsWhenItCannotCompare(t *testing.T) {
	dir := growthRepo(t, funcWith("F", 1))
	for _, revisions := range [][2]string{{"", ""}, {"no-such-revision", ""}, {"base", "no-such-revision"}} {
		if _, err := FindGrowth(context.Background(), dir, revisions[0], revisions[1], 15); err == nil {
			t.Errorf("base %q and head %q: got no error", revisions[0], revisions[1])
		}
	}
}

// grew compares two versions of one file.
func grew(before, after string) []Growth {
	return growthIn([]changedFile{{"p/a.go", []byte("package p\n\n" + before), []byte("package p\n\n" + after)}}, 15)
}

func TestGrowthHasNoExceptions(t *testing.T) {
	const why = "//nolint:gocyclo // one case per state\n"
	for name, tc := range map[string]struct{ before, after string }{
		"a new function":                     {"", why + funcWith("F", 20)},
		"a function that grows":              {funcWith("F", 10), why + funcWith("F", 20)},
		"a function that was excused before": {why + funcWith("F", 20), why + funcWith("F", 21)},
	} {
		if got := grew(tc.before, tc.after); len(got) != 1 {
			t.Errorf("%s: got %+v, want one finding", name, got)
		}
	}
	if got := grew(why+funcWith("F", 20), why+funcWith("F", 20)+funcWith("G", 3)); len(got) != 0 {
		t.Errorf("a function that the change left alone: got %+v", got)
	}
}

func TestGrowthReportsANewInitAsNew(t *testing.T) {
	got := grew(funcWith("init", 9), funcWith("init", 9)+funcWith("init", 15))
	if len(got) != 1 || got[0].Before != 0 || got[0].After != 16 {
		t.Errorf("got %+v, want the second init as new", got)
	}
}

func TestGrowthTellsFunctionsApart(t *testing.T) {
	version := func(a, b, lit int) string {
		return "type A struct{}\ntype B struct{}\n" +
			strings.Replace(funcWith("Run", a), "func ", "func (A) ", 1) +
			strings.Replace(funcWith("Run", b), "func ", "func (*B) ", 1) +
			"var lit = " + strings.Replace(funcWith("", lit), "func ", "func", 1)
	}
	for want, after := range map[string]string{
		"(A).Run": version(21, 20, 20), "(*B).Run": version(20, 21, 20), "lit": version(20, 20, 21),
	} {
		got := grew(version(20, 20, 20), after)
		if len(got) != 1 || got[0].Name != want || got[0].Before != 21 || got[0].After != 22 {
			t.Errorf("%s: got %+v", want, got)
		}
	}
}

// Git reports a file that moved as one file removed and another added.
func TestGrowthFollowsFunctionsToAnotherPackage(t *testing.T) {
	src := func(funcs ...string) []byte { return []byte("package p\n\n" + strings.Join(funcs, "")) }
	f, g, small := funcWith("F", 16), funcWith("G", 18), funcWith("F", 2)
	for name, tc := range map[string]struct {
		files []changedFile
		want  string
	}{
		"a file moves":                   {[]changedFile{{"p/a.go", src(f, g), nil}, {"q/a.go", nil, src(f, g)}}, ""},
		"F stays behind in another file": {[]changedFile{{"p/a.go", src(f, g), nil}, {"p/b.go", nil, src(f)}, {"q/a.go", nil, src(g)}}, ""},
		"F is copied":                    {[]changedFile{{"p/a.go", src(f), src(f)}, {"b/a.go", nil, src(f)}}, "b/a.go F 0>17"},
		"G is copied, and both are simpler": {[]changedFile{
			{"p/a.go", src(g), src(funcWith("G", 17))}, {"q/a.go", nil, src(funcWith("G", 16))},
		}, "q/a.go G 0>17"},
		"two packages trade with two others": {[]changedFile{
			{"a/a.go", src(f), nil}, {"d/a.go", nil, src(f)}, {"b/b.go", src(f), nil}, {"c/b.go", nil, src(f)},
			{"a/h.go", src(funcWith("H", 1)), nil}, {"c/h.go", nil, src(funcWith("H", 1))},
		}, ""},
		"G grows on the way": {[]changedFile{{"p/a.go", src(f, g), nil}, {"q/a.go", nil, src(f, funcWith("G", 20))}}, "q/a.go G 19>21"},
		"two move, and one grows": {[]changedFile{
			{"p/a.go", src(f), nil}, {"q/a.go", nil, src(f)},
			{"r/a.go", src(funcWith("F", 15)), nil}, {"s/a.go", nil, src(funcWith("F", 19))},
		}, "s/a.go F 16>20"},
		// Two packages can each have an F. What happens to one says nothing about
		// the other, even when the numbers would fit a trade.
		"p.F grows as q.F is cut": {[]changedFile{{"p/a.go", src(f), src(funcWith("F", 20))}, {"q/a.go", src(funcWith("F", 20)), src(small)}}, "p/a.go F 17>21"},
		"p.F grows as q.F goes":   {[]changedFile{{"p/a.go", src(f), src(funcWith("F", 20))}, {"q/a.go", src(funcWith("F", 20)), nil}}, "p/a.go F 17>21"},
		"q.F is replaced by p.F":  {[]changedFile{{"p/a.go", src(f), nil}, {"q/a.go", src(small), src(f)}}, "q/a.go F 3>17"},
		// Variants for each platform share a package. One that grows is reported,
		// unless another shrinks from above it in the same change.
		"one variant grows": {[]changedFile{
			{"p/a_linux.go", src(funcWith("F", 19)), src(funcWith("F", 19) + "// edited")}, {"p/a_darwin.go", src(funcWith("F", 9)), src(funcWith("F", 17))},
		}, "p/a_darwin.go F 10>18"},
		"one variant grows as a larger one shrinks": {[]changedFile{
			{"p/a_linux.go", src(funcWith("F", 19)), src(funcWith("F", 14))}, {"p/a_darwin.go", src(funcWith("F", 9)), src(funcWith("F", 17))},
		}, ""},
	} {
		var got []string
		for _, w := range growthIn(tc.files, 15) {
			got = append(got, fmt.Sprintf("%s %s %d>%d", w.File, w.Name, w.Before, w.After))
		}
		if strings.Join(got, ", ") != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

// Nobody edits generated code by hand, the build owns syntax errors, and a
// function without a body has no branches.
func TestGrowthSkipsWhatGocycloSkips(t *testing.T) {
	over := "package p\n\n" + funcWith("F", 20)
	got := growthIn([]changedFile{
		{"p/generated.go", nil, []byte("// Code generated by x. DO NOT EDIT.\n\n" + over)},
		{"p/broken.go", nil, []byte(over + "\nfunc {")},
		{"p/a.go", nil, []byte(over + "\nfunc inAssembly(x int)\n")},
	}, 15)
	if len(got) != 1 || got[0].File != "p/a.go" || got[0].Name != "F" {
		t.Errorf("got %+v, want F in p/a.go alone", got)
	}
}

// The rule itself, over every pair of sizes near the limit: a change is reported
// exactly when it raises a function's complexity and leaves it over the limit.
func TestGrowthProperties(t *testing.T) {
	params := gopter.DefaultTestParameters()
	params.MinSuccessfulTests = 1000
	params.MaxSize = 8
	properties := gopter.NewProperties(params)
	size := gen.IntRange(0, 24)

	properties.Property("reports growth past the limit and nothing else", prop.ForAll(
		func(before, after, limit int) bool {
			got := growthIn([]changedFile{{
				"p/a.go",
				[]byte("package p\n\n" + funcWith("F", before)), []byte("package p\n\n" + funcWith("F", after)),
			}}, limit)
			if after <= before || after+1 <= limit {
				return len(got) == 0
			}
			return len(got) == 1 && got[0].Before == before+1 && got[0].After == after+1
		}, size, size, gen.IntRange(1, 24)))

	// The code is a list of functions, each in one of three files. Two of the
	// names repeat, as init does.
	type placed struct{ name, file, branches int }
	function := gopter.CombineGens(gen.IntRange(0, 9), gen.IntRange(0, 2), size).Map(
		func(v []any) placed { return placed{v[0].(int), v[1].(int), v[2].(int)} })
	code := gen.SliceOf(function)
	source := func(funcs []placed, file int) []byte {
		var src []byte
		for _, f := range funcs {
			if f.file != file {
				continue
			}
			if src == nil {
				src = []byte("package p\n\n")
			}
			name := fmt.Sprintf("F%d", f.name)
			if f.name < 2 {
				name = []string{"init", "_"}[f.name]
			}
			src = append(src, funcWith(name, f.branches)...)
		}
		return src
	}
	onePackage := []string{"p/a.go", "p/b.go", "p/c.go"}
	packages := gen.OneConstOf(onePackage, []string{"p/a.go", "p/b.go", "q/c.go"}, []string{"p/a.go", "q/b.go", "r/c.go"})
	diff := func(names []string, before, after []placed) []Growth {
		var files []changedFile
		for file, name := range names {
			files = append(files, changedFile{name, source(before, file), source(after, file)})
		}
		return growthIn(files, 15)
	}

	properties.Property("simplifying, moving, removing, and adding small functions is never reported", prop.ForAll(
		func(funcs, added []placed, moves, cuts []int, dropped int) string {
			after := slices.Clone(funcs)
			for i := range min(len(after), len(moves)) {
				after[i].file = moves[i]
				after[i].branches = max(0, after[i].branches-cuts[i])
			}
			after = after[min(dropped, len(after)):]
			for _, f := range added {
				f.branches = min(f.branches, 14)
				after = append(after, f)
			}
			if got := diff(onePackage, funcs, after); len(got) > 0 {
				return fmt.Sprintf("%+v", got)
			}
			return ""
		}, code, code, gen.SliceOfN(8, gen.IntRange(0, 2)), gen.SliceOfN(8, gen.IntRange(0, 9)), gen.IntRange(0, 2)))

	properties.Property("moving functions between packages is never reported when their names differ", prop.ForAll(
		func(names []string, funcs []placed, moves []int) bool {
			for i := range funcs {
				funcs[i].name = i + 2
			}
			after := slices.Clone(funcs)
			for i := range min(len(after), len(moves)) {
				after[i].file = moves[i]
			}
			return len(diff(names, funcs, after)) == 0
		}, packages, code, gen.SliceOfN(8, gen.IntRange(0, 2))))

	properties.Property("one more function over the limit is always reported", prop.ForAll(
		func(names []string, funcs []placed, extra placed) bool {
			extra.branches += 15
			return len(diff(names, funcs, append(slices.Clone(funcs), extra))) > 0
		}, packages, code, function))

	properties.Property("one function that grows over the limit is reported alone, wherever it moves", prop.ForAll(
		func(names []string, funcs []placed, grown placed, more, file int) string {
			after := grown
			after.branches, after.file = max(15, grown.branches+more), file
			got := diff(names, append(slices.Clone(funcs), grown), append(slices.Clone(funcs), after))
			if len(got) != 1 || got[0].Before != grown.branches+1 || got[0].After != after.branches+1 {
				return fmt.Sprintf("%+v", got)
			}
			return ""
		}, packages, code, function, gen.IntRange(1, 9), gen.IntRange(0, 2)))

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
