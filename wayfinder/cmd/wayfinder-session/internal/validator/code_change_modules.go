package validator

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// codeTarget is where BUILD's build and test gates run: the repository that
// holds the change, and the directories inside it whose builds cover the
// change. A Go build from a module's root does not build a module nested
// below it, even when a go.work above both lists it, so a change to a nested
// module runs the gates in that module.
type codeTarget struct {
	dir    string   // the repository the code checks looked at
	builds []string // where the build and tests run: dir, or the modules the change touches
}

// inDir is a target that builds and tests dir alone, as for a session whose
// type checks no code change.
func inDir(dir string) codeTarget { return codeTarget{dir: dir, builds: []string{dir}} }

// note says where the build and tests ran when that is not only the
// repository, for the verification stamp; "" otherwise.
func (c codeTarget) note() string {
	if len(c.builds) == 1 && c.builds[0] == c.dir {
		return ""
	}
	return strings.Join(c.builds, ", ")
}

// buildDirs returns the directories the build and test gates should run in
// for a change to files, given as slash-separated paths from the top of the
// worktree at root, in the repository directory dir. A changed Go file or
// go.mod or go.sum builds in the nearest module below dir that holds it, or in
// dir when its module is dir's own; any other changed code builds in dir, as
// its toolchain reads dir. Documentation adds nothing. A change to go.work
// builds in dir: which modules it covers is the go command's to say, and
// running from dir is what the gates did before modules were told apart.
// dir comes first and the rest are sorted, without repeats; with nothing
// selected, dir alone is returned.
func buildDirs(root, dir string, files []string) []string {
	within, err := filepath.Rel(root, dir)
	if err != nil || within == ".." || strings.HasPrefix(within, ".."+string(filepath.Separator)) {
		return []string{dir}
	}
	within = filepath.ToSlash(within)
	inRepo := false
	var modules []string
	for _, file := range files {
		if !isChangedCode(file) {
			continue
		}
		module := nestedGoModule(root, within, file)
		if module == "" {
			inRepo = true
		} else if !slices.Contains(modules, module) {
			modules = append(modules, module)
		}
	}
	slices.Sort(modules)
	var dirs []string
	if inRepo || len(modules) == 0 {
		dirs = append(dirs, dir)
	}
	for _, module := range modules {
		dirs = append(dirs, filepath.Join(root, filepath.FromSlash(module)))
	}
	return dirs
}

// nestedGoModule is the directory, from root, of the nearest module strictly
// below within that holds file, or "" when file is not a Go input or its
// module is within's own.
func nestedGoModule(root, within, file string) string {
	name := path.Base(file)
	if path.Ext(name) != ".go" && name != "go.mod" && name != "go.sum" {
		return ""
	}
	for dir := path.Dir(file); dir != within && dir != "."; dir = path.Dir(dir) {
		if within != "." && !strings.HasPrefix(dir, within+"/") {
			return ""
		}
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(dir), "go.mod")); err == nil {
			return dir
		}
	}
	return ""
}
