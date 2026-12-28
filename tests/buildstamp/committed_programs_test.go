package buildstamp_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

// programHeaders are the first bytes of a compiled program: ELF on Linux, and
// Mach-O on macOS for one architecture or several. Each has a 32-bit and a
// 64-bit form.
var programHeaders = []string{
	"\x7fELF",
	"\xcf\xfa\xed\xfe", "\xce\xfa\xed\xfe",
	"\xca\xfe\xba\xbe", "\xca\xfe\xba\xbf",
}

// `go build ./cmd/x` leaves its program in the directory it ran from, one
// `git add -A` away from the history. .gitignore only stops the names it knows,
// so look at what git holds instead.
func TestNoCompiledProgramIsCommitted(t *testing.T) {
	for _, name := range stagedPrograms(t, sourceRoot(t)) {
		t.Errorf("%s is a compiled program; remove it with `git rm --cached` and ignore its path", name)
	}
}

func TestStagedProgramsAreFoundWhateverTheWorkingCopySays(t *testing.T) {
	repo := gittest.NewRepo(t)
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Written out again, so that a header lost from programHeaders shows here.
	want := []string{"linux", "mac 32", "mac 64", "mac universal", "mac universal 64"}
	for i, header := range []string{"\x7fELF", "\xce\xfa\xed\xfe", "\xcf\xfa\xed\xfe", "\xca\xfe\xba\xbe", "\xca\xfe\xba\xbf"} {
		write(want[i], header+"\x00\n\x00")
	}
	write("empty", "")
	write("notes.txt", "ELF is a file format.\n")
	gittest.Run(t, repo, "add", "-A")

	// The next commit takes what is staged, not what is on disk.
	write(want[0], "text now\n")
	if err := os.Remove(filepath.Join(repo, want[1])); err != nil {
		t.Fatal(err)
	}

	if got := stagedPrograms(t, repo); !slices.Equal(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}
}

// stagedPrograms returns the names of the compiled programs in repo's index.
func stagedPrograms(t *testing.T, repo string) []string {
	t.Helper()
	index, err := gittest.Command(t, repo, "ls-files", "--stage", "-z").Output()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	var objects strings.Builder
	for entry := range strings.SplitSeq(string(index), "\x00") {
		// "<mode> <object> <stage>\t<name>", where 100 is a regular file.
		meta, name, ok := strings.Cut(entry, "\t")
		if fields := strings.Fields(meta); ok && strings.HasPrefix(meta, "100") {
			names = append(names, name)
			objects.WriteString(fields[1] + "\n")
		}
	}
	if len(names) == 0 {
		t.Fatal("git lists no files, so there is nothing to check")
	}

	cmd := gittest.Command(t, repo, "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(objects.String())
	contents, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var programs []string
	for _, name := range names {
		// "<object> blob <size>\n<content>\n"
		info, rest, _ := bytes.Cut(contents, []byte("\n"))
		var object string
		var size int
		if _, err := fmt.Sscanf(string(info), "%s blob %d", &object, &size); err != nil || size >= len(rest) {
			t.Fatalf("git returned %q for %s, and %d bytes after it", info, name, len(rest))
		}
		if slices.Contains(programHeaders, string(rest[:min(size, 4)])) {
			programs = append(programs, name)
		}
		contents = rest[size+1:]
	}
	return programs
}
