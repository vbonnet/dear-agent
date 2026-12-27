package validator

import (
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// This file says which toolchain BUILD's gates run in a directory and which
// changed files that toolchain checks. A Go module with a JavaScript package
// inside it builds and tests Go alone, so a change to the JavaScript would
// otherwise pass every gate without being built.

// sourceLanguages maps a source extension to the language whose toolchain
// builds it, in the names the gates' command tables use.
var sourceLanguages = map[string]string{
	".go": "go", ".py": "python", ".rs": "rust", ".java": "java",
	".js": "javascript", ".jsx": "javascript", ".ts": "javascript", ".tsx": "javascript",
	".c": "c++", ".cpp": "c++", ".cc": "c++", ".cxx": "c++",
}

// fileLanguage is the language whose toolchain reads a slash-separated changed
// path, or "" for a path no one language owns, such as a Makefile or a file
// that is not code.
func fileLanguage(file string) string {
	if language, ok := sourceLanguages[path.Ext(file)]; ok {
		return language
	}
	if isRequirementsFile(file) {
		return "python"
	}
	if isVendorManifest(file) {
		return "go"
	}
	return buildInputNames[path.Base(file)]
}

// gateLanguage is the toolchain Gate 9 runs in dir, whose code files are
// codeFiles: the one dir's manifest names, as the build and tests gates pick
// it, else the language most of the code files are in. Picking by manifest
// first keeps both gates on one toolchain, so a Go module with C files in it
// is not handed to make.
//
// Without a manifest only dir's own files count, not those of a Go module
// nested below it, whose go.mod makes them that module's: a root that only
// holds modules is not a Go package go build can run in.
func gateLanguage(dir string, codeFiles []string) (string, error) {
	language, err := detectProjectLanguage(dir)
	workspaceOnly := language == "go" && fileExists(filepath.Join(dir, "go.work")) && !fileExists(filepath.Join(dir, "go.mod"))
	if err == nil && !workspaceOnly {
		return languageFamily(language), nil
	}
	own := slices.DeleteFunc(slices.Clone(codeFiles), func(file string) bool {
		relative, err := filepath.Rel(dir, file)
		if err != nil {
			return false
		}
		name := filepath.ToSlash(relative)
		lang := codeLanguage(dir, name)
		owner, _, found := owningProject(dir, ".", name, lang)
		if workspaceOnly {
			// A workspace can share its root with a non-Go application.
			return !found || owner != "." || lang == "go"
		}
		return found && owner != "."
	})
	if workspaceOnly && len(own) == 0 {
		return "go", nil
	}
	return detectLanguage(own)
}

// languageFamily folds TypeScript into JavaScript: npm builds and tests both.
func languageFamily(language string) string {
	if language == "typescript" {
		return "javascript"
	}
	return language
}

// builtLanguages are the languages whose files BUILD's gates run a build or
// test command for in dir: the build and tests gates' language when they have
// commands for it there, and Gate 9's when it has.
func builtLanguages(dir string) []string {
	var languages []string
	if language, err := detectProjectLanguage(dir); err == nil && compilationRuns(dir, language) {
		languages = append(languages, languageFamily(language))
	}
	if files, err := findCodeFiles(dir); err == nil && len(files) > 0 {
		if language, err := gateLanguage(dir, files); err == nil && !slices.Contains(languages, language) {
			if _, supported := buildCommandFor(language); supported {
				languages = append(languages, language)
			}
		}
	}
	if goWithoutModule(dir) != "" {
		languages = slices.DeleteFunc(languages, func(language string) bool { return language == "go" })
	}
	return languages
}

// compilationRuns reports whether the build and tests gates have commands for
// language in dir, as runBuild and runTests choose them.
func compilationRuns(dir, language string) bool {
	switch language {
	case "go", "python", "javascript", "typescript", "rust":
		return true
	case "java":
		return fileExists(filepath.Join(dir, "pom.xml")) || fileExists(filepath.Join(dir, "build.gradle"))
	default:
		return false
	}
}

// This is the one rule that says whether a changed code file was checked.
// Each changed file has an owning project: the nearest directory at or above
// it, up to the top of the worktree, that holds a manifest for its language.
// The file is checked only when a build of its language ran in that directory,
// or in a directory below it that holds the file, as a build in a package of a
// Go module does. Everything else is unbuilt, and a code project's BUILD is
// rejected while any of it is. Judging each file on its own is what keeps a
// broken package from passing beside a built one.

// projectManifests are the files that make a directory a project of a
// language: the directory its toolchain builds and tests from. A Python
// requirements file, such as requirements-dev.txt, counts too.
var projectManifests = map[string][]string{
	"go":         {"go.mod"},
	"javascript": {"package.json"},
	"rust":       {"Cargo.toml"},
	"python":     {"pyproject.toml", "setup.py", "setup.cfg"},
	"java":       {"pom.xml", "build.gradle", "build.gradle.kts"},
	"c++":        {"Makefile", "GNUmakefile", "makefile", "CMakeLists.txt"},
}

// hasManifest reports whether dir holds a project manifest for language.
func hasManifest(dir, language string) bool {
	if slices.ContainsFunc(projectManifests[language], func(name string) bool { return fileExists(filepath.Join(dir, name)) }) {
		return true
	}
	if language != "python" {
		return false
	}
	matches, err := filepath.Glob(filepath.Join(dir, "requirements*.txt"))
	return err == nil && len(matches) > 0
}

// codeLanguage is the language whose toolchain builds a changed path, from the
// top of the worktree at root: fileLanguage's, except that C and C++ in a
// directory that holds Go source are Go's, because cgo compiles them with that
// package.
func codeLanguage(root, file string) string {
	language := fileLanguage(file)
	if language == "c++" && holdsGo(filepath.Join(root, filepath.FromSlash(path.Dir(file)))) {
		return "go"
	}
	return language
}

// owningProject is the owning project directory of a changed file in
// language, both slash-separated from the top of the worktree at root, the
// languages whose builds there check the file, and whether there is one. A
// directory below repo with a testdata element on its path below repo is a
// fixture: its files, in any language, belong to the nearest project around
// the testdata directory, of whatever language, since that project's tests
// read them, and a manifest inside the fixture is ignored. repo itself may sit
// under a testdata directory and is then an ordinary project. A go.work or
// go.work.sum belongs to the directory that holds it, the workspace its go
// command reads.
func owningProject(root, repo, file, language string) (string, []string, bool) {
	if isLiveWorkspaceFile(root, repo, file) {
		return path.Dir(file), []string{language}, true
	}
	return nearestProject(repo, file, language, func(dir, l string) bool {
		return hasManifest(filepath.Join(root, filepath.FromSlash(dir)), l)
	})
}

// nearestProject is owningProject's walk up from file, with has saying
// whether a slash-separated directory holds a manifest for a language, so
// that the same rule can be asked of the worktree or of the base commit.
func nearestProject(repo, file, language string, has func(dir, language string) bool) (string, []string, bool) {
	candidates := []string{language}
	if isFixtureDir(repo, path.Dir(file)) {
		candidates = slices.Sorted(maps.Keys(projectManifests))
	}
	for dir := path.Dir(file); ; dir = path.Dir(dir) {
		if !isFixtureDir(repo, dir) {
			if found := slices.DeleteFunc(slices.Clone(candidates), func(l string) bool { return !has(dir, l) }); len(found) > 0 {
				return dir, found, true
			}
		}
		if dir == "." {
			return "", nil, false
		}
	}
}

// isFixtureDir reports whether dir, from the top of the worktree, is at or
// below a testdata directory that is itself below repo.
func isFixtureDir(repo, dir string) bool {
	if repo == "." {
		return isTestdata(dir)
	}
	inside, below := strings.CutPrefix(dir, repo+"/")
	return below && isTestdata(inside)
}

// isLiveWorkspaceFile reports whether a changed path is a go.work or
// go.work.sum that a go command reads: one outside any testdata directory
// below repo whose go.work still exists. A deleted go.work belongs to the module around
// it, whose build shows whether it builds without the workspace.
func isLiveWorkspaceFile(root, repo, file string) bool {
	if !isWorkspaceFile(file) || isFixtureDir(repo, path.Dir(file)) {
		return false
	}
	// A deleted go.work.sum beside a go.work that stays is still read
	// through that go.work.
	return pathExists(filepath.Join(root, filepath.FromSlash(file))) ||
		path.Base(file) == "go.work.sum" && pathExists(filepath.Join(root, filepath.FromSlash(path.Dir(file)), "go.work"))
}

// isWorkspaceFile reports whether a changed path is a go.work or its
// go.work.sum.
func isWorkspaceFile(file string) bool {
	name := path.Base(file)
	return name == "go.work" || name == "go.work.sum"
}

// goIgnores reports whether go build ./... and go test ./... run in the
// directory at skip file, both slash-separated from the top of the worktree
// at root. The go command ignores directory and file names that begin with a
// dot or an underscore, and ./... matches no package under a vendor
// directory: a vendored package is built only through an import, which
// vendor/modules.txt records by listing it, and the names the go command
// ignores stay ignored inside a listed package. vendor/modules.txt itself is
// read by every build of the module. A testdata fixture is read by the tests,
// not built, so it is not skipped this way, but only when the go command
// reaches it: the path above the testdata directory is checked first, so a
// fixture under an ignored or unlisted directory stays skipped.
func goIgnores(root, at, file string) bool {
	below := file
	if at != "." {
		below = strings.TrimPrefix(file, at+"/")
	}
	if below == "vendor/modules.txt" {
		return false
	}
	names := strings.Split(below, "/")
	vendored := false
	for i, name := range names {
		if i < len(names)-1 && name == "testdata" {
			return false
		}
		if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			return true
		}
		if name == "vendor" && !vendored && i < len(names)-1 {
			vendor := path.Join(at, strings.Join(names[:i+1], "/"))
			if !vendorLists(filepath.Join(root, filepath.FromSlash(vendor), "modules.txt"), strings.Join(names[i+1:len(names)-1], "/")) {
				return true
			}
			// A listed package is built, but its ignored names still are not.
			vendored = true
		}
	}
	return false
}

// vendorLists reports whether the vendor/modules.txt at list names the
// package pkg, as go mod vendor does for each package the build imports.
func vendorLists(list, pkg string) bool {
	data, err := os.ReadFile(list)
	return err == nil && slices.Contains(strings.Split(string(data), "\n"), pkg)
}

// within reports whether the slash-separated path p is parent or below it.
func within(parent, p string) bool {
	return parent == "." || p == parent || strings.HasPrefix(p, parent+"/")
}

// unbuiltFile is a changed code file that no build BUILD ran checks.
type unbuiltFile struct {
	file, language string
	owner          string // its owning project, or "" when none holds it
}

func (u unbuiltFile) String() string { return fmt.Sprintf("%s (%s)", u.file, u.language) }

// unbuiltCode returns the changed files, from the top of the worktree at root,
// that no build of their language in dirs checks, by the rule above. repo is
// the declared Repo, which decides what counts as a testdata fixture, and
// base is the commit the change starts from, which says who held a deleted
// file.
func unbuiltCode(root, repo, base string, dirs, files []string) []unbuiltFile {
	built := make(map[string][]string, len(dirs))
	for _, dir := range dirs {
		built[dir] = builtLanguages(dir)
	}
	repoPath := worktreePath(root, repo)
	var baseFiles baseTree
	var unbuilt []unbuiltFile
	for _, file := range files {
		if !isLiveWorkspaceFile(root, repoPath, file) && !pathExists(filepath.Join(root, filepath.FromSlash(file))) {
			if baseFiles == nil {
				baseFiles = readBaseTree(root, base)
			}
			if u, ok := unbuiltRemoval(root, repoPath, baseFiles, built, dirs, file); !ok {
				unbuilt = append(unbuilt, u)
			}
			continue
		}
		if u, ok := unbuiltPresent(root, repoPath, built, dirs, file); !ok {
			unbuilt = append(unbuilt, u)
		}
	}
	return unbuilt
}

// unbuiltPresent judges a changed file the worktree still holds, or a live
// workspace file, by the rule above against the builds in dirs, whose
// languages are built, and reports whether it counts as built.
func unbuiltPresent(root, repo string, built map[string][]string, dirs []string, file string) (unbuiltFile, bool) {
	language := codeLanguage(root, file)
	if language == "" {
		return unbuiltFile{}, true
	}
	owner, checkers, owned := owningProject(root, repo, file, language)
	if !owned && !pathExists(filepath.Join(root, filepath.FromSlash(file))) {
		return unbuiltFile{}, true
	}
	checked := owned && slices.ContainsFunc(dirs, func(dir string) bool {
		at := worktreePath(root, dir)
		if isLiveWorkspaceFile(root, repo, file) {
			// A workspace root is no module: the members its go.work
			// uses build it, each reading the file.
			return slices.Contains(built[dir], "go") && readsWorkspace(root, dir, file)
		}
		return within(owner, at) && within(at, file) && slices.ContainsFunc(checkers, func(checker string) bool {
			return slices.Contains(built[dir], checker) && (checker != "go" || !goIgnores(root, at, file))
		})
	})
	return unbuiltFile{file: file, language: language, owner: owner}, checked
}

// pathExists reports whether anything, a link included, is at path.
func pathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// readsWorkspace reports whether the Go build in dir reads the workspace file
// at the slash-separated path file: dir is a module that go.work uses. A
// workspace root is no module, so the members it lists build its go.work.
func readsWorkspace(root, dir, file string) bool {
	work := filepath.Join(root, filepath.FromSlash(path.Dir(file)), "go.work")
	active := activeGoWork(dir)
	if active == "" || !samePath(active, work) {
		return false
	}
	members, _ := workspaceMembers(root, ".", path.Dir(file))
	return slices.Contains(members, worktreePath(root, dir))
}

// worktreePath is dir, an absolute path in the worktree at root, as a
// slash-separated path from root.
func worktreePath(root, dir string) string {
	relative, err := filepath.Rel(root, dir)
	if err != nil {
		return dir
	}
	return filepath.ToSlash(relative)
}

// holdsGo reports whether dir holds a Go source file, so that it is a package
// cgo builds.
func holdsGo(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(entries, func(entry os.DirEntry) bool {
		return !entry.IsDir() && path.Ext(entry.Name()) == ".go"
	})
}

// requireBuiltCode returns the changed code files that no build in dirs
// checks, for the verification stamp, and rejects a feature, bugfix or
// refactor change while there is any: a build that never read a file says
// nothing about it. An infrastructure change only names them.
func requireBuiltCode(change codeChange, dirs []string, where string, check codeCheck) ([]string, error) {
	unbuilt := unbuiltCode(change.root, change.dir, change.base, dirs, change.files)
	names := make([]string, 0, len(unbuilt))
	var languages, details []string
	for _, u := range unbuilt {
		names = append(names, u.String())
		if !slices.Contains(languages, u.language) {
			languages = append(languages, u.language)
		}
		if u.owner == "" {
			details = append(details, fmt.Sprintf("%s, which no %s project holds", u, u.language))
		} else {
			details = append(details, fmt.Sprintf("%s, whose project is %s", u, filepath.Join(change.root, filepath.FromSlash(u.owner))))
		}
	}
	if len(unbuilt) == 0 || check != codeBuilt {
		return names, nil
	}
	slices.Sort(languages)
	reason := fmt.Sprintf("BUILD can't verify the %s changes in %s: %s. %s",
		strings.Join(languages, " and "), where, listPaths(details), ranBuilds(dirs))
	return nil, NewValidationError(codeChangeAction, reason,
		"Set Repo to the project directory named for each file, or split the change into one session per project, so that each file's own project is built and tested. A file no project holds needs its language's manifest, such as go.mod, package.json, Cargo.toml, pyproject.toml, requirements.txt, pom.xml, build.gradle or a Makefile, at or above it. If this project changes no code BUILD must build, say why on a No code change line\n\n"+codeChangeFormat)
}

// ranBuilds says which builds BUILD runs in dirs, for a rejection, so that it
// describes only commands that ran.
func ranBuilds(dirs []string) string {
	var ran []string
	for _, dir := range dirs {
		if languages := builtLanguages(dir); len(languages) > 0 {
			ran = append(ran, strings.Join(languages, " and ")+" in "+dir)
		}
	}
	if len(ran) == 0 {
		return "BUILD runs no build there"
	}
	return "BUILD builds and tests " + strings.Join(ran, "; ")
}
