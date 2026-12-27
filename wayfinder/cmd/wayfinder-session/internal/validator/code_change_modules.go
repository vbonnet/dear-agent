package validator

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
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
// worktree at root, in the repository directory dir:
//
//   - a changed Go file, go.mod or go.sum builds in the nearest module below
//     dir that holds it, or in dir when its module is dir's own. A module
//     under a testdata directory is a fixture, which the go command ignores,
//     so its files count as the module's that holds the testdata directory;
//   - a changed go.work or go.work.sum builds the modules that go.work lists
//     inside dir, since a workspace root is no module go build can run in;
//   - any other changed code builds in dir, as its toolchain reads dir.
//
// dir is kept whenever it is a Go module itself, so a root module that uses a
// changed nested module, through a replace directive or the workspace, is
// still compiled against it. Documentation adds nothing. dir comes first and
// the rest are sorted, without repeats; with nothing selected, dir alone is
// returned.
func buildDirs(root, dir string, files []string) []string {
	within, err := filepath.Rel(root, dir)
	if err != nil || within == ".." || strings.HasPrefix(within, ".."+string(filepath.Separator)) {
		return []string{dir}
	}
	modules, inRepo := changedModules(root, filepath.ToSlash(within), files)
	var dirs []string
	if inRepo || len(modules) == 0 || fileExists(filepath.Join(dir, "go.mod")) {
		dirs = append(dirs, dir)
	}
	for _, module := range modules {
		dirs = append(dirs, filepath.Join(root, filepath.FromSlash(module)))
	}
	return dirs
}

// changedModules returns the modules below within, from root, that the
// changed files select, and whether any changed code builds in within itself.
func changedModules(root, within string, files []string) (modules []string, inRepo bool) {
	add := func(module string) {
		switch {
		case module == "" || module == within:
			inRepo = true
		case !slices.Contains(modules, module):
			modules = append(modules, module)
		}
	}
	for _, file := range files {
		if !isChangedCode(file) {
			continue
		}
		if name := path.Base(file); name == "go.work" || name == "go.work.sum" {
			members, ok := workspaceMembers(root, within, path.Dir(file))
			if !ok {
				inRepo = true
			}
			for _, member := range members {
				add(member)
			}
			continue
		}
		add(nestedGoModule(root, within, file))
	}
	slices.Sort(modules)
	return modules, inRepo
}

// nestedGoModule is the directory, from root, of the nearest module strictly
// below within that holds file, or "" when file is not a Go input or its
// module is within's own. A directory at or below a testdata element is never
// that module.
func nestedGoModule(root, within, file string) string {
	name := path.Base(file)
	if path.Ext(name) != ".go" && name != "go.mod" && name != "go.sum" {
		return ""
	}
	for dir := path.Dir(file); dir != within && dir != "."; dir = path.Dir(dir) {
		if within != "." && !strings.HasPrefix(dir, within+"/") {
			return ""
		}
		if isTestdata(dir) {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(dir), "go.mod")); err == nil {
			return dir
		}
	}
	return ""
}

// workspaceMembers returns the modules, from root, that the go.work in
// workDir lists inside within: each a directory with a go.mod and outside any
// testdata directory. It reports false when the go.work cannot be read, so
// the caller builds within as before.
func workspaceMembers(root, within, workDir string) ([]string, bool) {
	workFile := filepath.Join(root, filepath.FromSlash(workDir), "go.work")
	data, err := os.ReadFile(workFile)
	if err != nil {
		return nil, false
	}
	work, err := modfile.ParseWork(workFile, data, nil)
	if err != nil {
		return nil, false
	}
	var members []string
	for _, use := range work.Use {
		member := filepath.FromSlash(use.Path)
		if !filepath.IsAbs(member) {
			member = filepath.Join(root, filepath.FromSlash(workDir), member)
		}
		relative, err := filepath.Rel(root, member)
		if err != nil {
			continue
		}
		relative = filepath.ToSlash(relative)
		inside := within == "." || relative == within || strings.HasPrefix(relative, within+"/")
		if inside && relative != ".." && !strings.HasPrefix(relative, "../") && !isTestdata(relative) && fileExists(filepath.Join(member, "go.mod")) {
			members = append(members, relative)
		}
	}
	return members, true
}
