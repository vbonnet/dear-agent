package validator

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
)

// codeTarget is where BUILD's build and test gates run: the repository that
// holds the change, and the directories inside it whose builds cover the
// change. Each changed file is built in its owning project, so a change to a
// nested module or crate runs the gates there.
type codeTarget struct {
	dir    string   // the repository the code checks looked at
	builds []string // where the build and tests run: dir, or the projects the change touches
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

// buildDirs returns the directories the build and test gates run in for a
// change to files, given as slash-separated paths from the top of the
// worktree at root, in the repository directory dir. It applies the rule
// unbuiltCode checks: each changed code file is built in its owning project
// (owningProject), or in dir when that project is above dir, so that the
// build runs where Repo points. A changed go.work outside testdata is built by
// the modules it uses inside dir. dir is kept whenever it is a Go module, so a
// root module that uses a changed nested module, through a replace directive
// or the workspace, is compiled against it. A directory the go command cannot
// build, such as a root that is only a go.work, is never picked for a Go
// file. dir comes first and the rest are sorted, without repeats; with
// nothing picked, dir alone is returned.
func buildDirs(root, dir string, files []string) []string {
	repo := worktreePath(root, dir)
	if repo == ".." || strings.HasPrefix(repo, "../") {
		return []string{dir}
	}
	picked, languages := changedProjects(root, repo, files)
	if consumes(dir, languages) && !slices.Contains(picked, repo) {
		picked = append(picked, repo)
	}
	if len(picked) == 0 {
		return []string{dir}
	}
	slices.SortFunc(picked, func(a, b string) int {
		switch {
		case a == repo:
			return -1
		case b == repo:
			return 1
		}
		return strings.Compare(a, b)
	})
	dirs := make([]string, 0, len(picked))
	for _, project := range picked {
		dirs = append(dirs, filepath.Join(root, filepath.FromSlash(project)))
	}
	return dirs
}

// consumes reports whether the repository dir is a project that may use the
// changed projects: a Go module, always, since a replace directive or the
// workspace can reach any module, a directory inside a module when a Go
// project changed, for the same reason, or a project with a manifest for one of the
// languages the change picked, such as a crate with a path dependency on a
// nested crate. Building it catches a nested API change that breaks it.
func consumes(dir string, languages []string) bool {
	if goWithoutModule(dir) == "" && (fileExists(filepath.Join(dir, "go.mod")) || slices.Contains(languages, "go")) {
		return true
	}
	return slices.ContainsFunc(languages, func(language string) bool { return language != "go" && hasManifest(dir, language) })
}

// fileTargets returns where one changed file is built, from root, and the
// languages it is built in there: its owning project, or repo when that
// project is above repo; the modules a live go.work uses, or repo when it
// cannot be read; and, for a build script no one language owns, such as a
// Makefile, the projects of its own directory, or under testdata the fixture's
// owning project. Nothing for a file no project holds.
func fileTargets(root, repo, file string) ([]string, []string) {
	language := codeLanguage(root, file)
	if language == "" {
		dir := path.Dir(file)
		if !isBuildInput(file) || !within(repo, dir) {
			return nil, nil
		}
		// A fixture's build script, like its code, belongs to the project
		// around the testdata directory, which owningProject finds.
		if !isFixtureDir(repo, dir) {
			return []string{dir}, projectLanguages(filepath.Join(root, filepath.FromSlash(dir)))
		}
	}
	owner, checkers, owned := owningProject(root, repo, file, language)
	switch {
	case !owned:
		return nil, nil
	case isLiveWorkspaceFile(root, repo, file):
		members, readable := workspaceMembers(root, repo, owner)
		if !readable {
			return []string{repo}, checkers
		}
		return members, checkers
	case within(repo, owner):
		return []string{owner}, checkers
	}
	return []string{repo}, checkers
}

// projectLanguages are the languages dir holds a project manifest for.
func projectLanguages(dir string) []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(projectManifests)), func(language string) bool { return !hasManifest(dir, language) })
}

// changedProjects returns the directories, from root, where the changed
// files are built: each one's owning project, or repo when that project is
// above repo, and the modules a changed go.work uses, without repeats, and
// the languages they are built in.
func changedProjects(root, repo string, files []string) (picked, languages []string) {
	pick := func(project string, checkers []string) {
		if len(checkers) == 0 {
			return
		}
		if slices.Equal(checkers, []string{"go"}) && goWithoutModule(filepath.Join(root, filepath.FromSlash(project))) != "" {
			return
		}
		for _, language := range checkers {
			if !slices.Contains(languages, language) {
				languages = append(languages, language)
			}
		}
		if !slices.Contains(picked, project) {
			picked = append(picked, project)
		}
	}
	for _, file := range files {
		dirs, checkers := fileTargets(root, repo, file)
		for _, dir := range dirs {
			pick(dir, checkers)
		}
	}
	return picked, languages
}

// workspaceMembers returns the modules, from root, that the go.work in
// workDir uses inside within: each a directory with a go.mod and outside any
// testdata directory. It reports false when the go.work cannot be read, so
// the caller builds within as before.
func workspaceMembers(root, within, workDir string) ([]string, bool) {
	uses, ok := workspaceUses(filepath.Join(root, filepath.FromSlash(workDir), "go.work"))
	if !ok {
		return nil, false
	}
	var members []string
	for _, member := range uses {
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

// workspaceUses returns the directories, absolute, that the go.work file
// workFile uses, and false when it cannot be read.
func workspaceUses(workFile string) ([]string, bool) {
	data, err := os.ReadFile(workFile)
	if err != nil {
		return nil, false
	}
	work, err := modfile.ParseWork(workFile, data, nil)
	if err != nil {
		return nil, false
	}
	uses := make([]string, 0, len(work.Use))
	for _, use := range work.Use {
		member := filepath.FromSlash(use.Path)
		if !filepath.IsAbs(member) {
			member = filepath.Join(filepath.Dir(workFile), member)
		}
		uses = append(uses, filepath.Clean(member))
	}
	return uses, true
}

// activeGoWork is the go.work the go command reads in dir, as it finds it:
// none with GOWORK=off, the file any other GOWORK but auto names, else, with
// GOWORK unset or auto, the nearest go.work at or above dir. "" when there is
// none.
func activeGoWork(dir string) string {
	switch gowork := os.Getenv("GOWORK"); gowork {
	case "off":
		return ""
	case "", "auto":
	default:
		return gowork
	}
	for parent := dir; ; parent = filepath.Dir(parent) {
		if work := filepath.Join(parent, "go.work"); fileExists(work) {
			return work
		}
		if filepath.Dir(parent) == parent {
			return ""
		}
	}
}

// goModule is the directory of the nearest go.mod at or above dir, or "".
func goModule(dir string) string {
	for parent := dir; ; parent = filepath.Dir(parent) {
		if fileExists(filepath.Join(parent, "go.mod")) {
			return parent
		}
		if filepath.Dir(parent) == parent {
			return ""
		}
	}
}

// goWithoutModule says why the go command cannot build dir as Go, or "" when
// it can. go build ./... and go test ./... run only inside a module, and in
// workspace mode only inside a module the active go.work uses, so the gates
// record a skip in any other directory, such as a root that is only a
// go.work, instead of running the go command there.
func goWithoutModule(dir string) string {
	module := goModule(dir)
	if work := activeGoWork(dir); work != "" && module != "" {
		// A go.work the go command cannot parse leaves the build to run and
		// report it, rather than reading as one that leaves the module out.
		if uses, ok := workspaceUses(work); ok && !slices.ContainsFunc(uses, func(use string) bool { return samePath(use, module) }) {
			module = ""
		}
	}
	switch {
	case module != "":
		return ""
	case fileExists(filepath.Join(dir, "go.work")) && !fileExists(filepath.Join(dir, "go.mod")):
		return "Go workspace root with no go.mod: go build ./... runs only in a module, so BUILD runs it in the workspace's modules"
	case activeGoWork(dir) != "":
		return "no module the Go workspace " + activeGoWork(dir) + " uses holds it: go build ./... runs only in one of them"
	}
	return "Go files with no go.mod: go build ./... runs only in a module"
}
