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
//     inside dir, since a workspace root is no module go build can run in. One
//     under testdata is a fixture, and builds the module that holds it;
//   - a changed Go input with no module but dir, when dir is no module,
//     builds nowhere: its module was removed, or dir is a workspace root;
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
		workspace := isWorkspaceFile(file)
		if workspace && !isTestdata(path.Dir(file)) {
			members, ok := workspaceMembers(root, within, path.Dir(file))
			if !ok {
				inRepo = true
			}
			for _, member := range members {
				add(member)
			}
			continue
		}
		if !workspace && !isGoModuleInput(file) {
			add("")
			continue
		}
		// A Go input, or a go.work fixture under testdata, builds in its
		// module. With none but within, and within no module, nothing builds
		// it: its module was removed, or within is a workspace root.
		module := nestedGoModule(root, within, file)
		if module == "" && !fileExists(filepath.Join(root, filepath.FromSlash(within), "go.mod")) {
			continue
		}
		add(module)
	}
	slices.Sort(modules)
	return modules, inRepo
}

// isGoModuleInput reports whether a changed path is one a module's own build
// reads: a Go source file, its go.mod or its go.sum.
func isGoModuleInput(file string) bool {
	name := path.Base(file)
	return path.Ext(name) == ".go" || name == "go.mod" || name == "go.sum"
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
