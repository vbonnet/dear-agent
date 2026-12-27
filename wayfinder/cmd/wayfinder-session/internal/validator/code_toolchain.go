package validator

import (
	"fmt"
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
	".c": "c++", ".cpp": "c++",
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
	return buildInputNames[path.Base(file)]
}

// gateLanguage is the toolchain Gate 9 runs in dir, whose code files are
// codeFiles: the one dir's manifest names, as the build and tests gates pick
// it, else the language most of the code files are in. Picking by manifest
// first keeps both gates on one toolchain, so a Go module with C files in it
// is not handed to make.
func gateLanguage(dir string, codeFiles []string) (string, error) {
	if language, err := detectProjectLanguage(dir); err == nil {
		return languageFamily(language), nil
	}
	return detectLanguage(codeFiles)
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

// unbuiltCode returns the changed files, from the top of the worktree at root,
// that no toolchain BUILD runs in dirs checks, each followed by its language,
// and how many changed files have a language at all. A file is checked when
// one of dirs holds it and builds its language there. C and C++ in a Go
// package count as Go's: cgo compiles them with the package.
func unbuiltCode(root string, dirs, files []string) (unbuilt []string, owned int) {
	built := make(map[string][]string, len(dirs))
	for _, dir := range dirs {
		built[dir] = builtLanguages(dir)
	}
	for _, file := range files {
		language := fileLanguage(file)
		if language == "" {
			continue
		}
		owned++
		abs := filepath.Join(root, filepath.FromSlash(file))
		checked := slices.ContainsFunc(dirs, func(dir string) bool {
			if !holds(dir, abs) {
				return false
			}
			languages := built[dir]
			return slices.Contains(languages, language) ||
				(language == "c++" && slices.Contains(languages, "go") && holdsGo(filepath.Dir(abs)))
		})
		if !checked {
			unbuilt = append(unbuilt, fmt.Sprintf("%s (%s)", file, language))
		}
	}
	return unbuilt, owned
}

// holds reports whether the absolute path file is dir or below it.
func holds(dir, file string) bool {
	relative, err := filepath.Rel(dir, file)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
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

// unbuiltLanguages names the languages of unbuiltCode's entries, sorted, for
// a message.
func unbuiltLanguages(unbuilt []string) string {
	var languages []string
	for _, entry := range unbuilt {
		open := strings.LastIndex(entry, " (")
		if language := strings.TrimSuffix(entry[open+2:], ")"); !slices.Contains(languages, language) {
			languages = append(languages, language)
		}
	}
	slices.Sort(languages)
	return strings.Join(languages, " and ")
}

// requireBuiltCode rejects a code project's change when none of its code is in
// a language BUILD's gates build where they run, and returns the files that
// are not built for the verification stamp otherwise. A change that is partly
// built passes with the rest named, so that a Go change beside a script or a
// web asset can complete; one with nothing built would pass every gate on
// commands that never read it.
func requireBuiltCode(change codeChange, dirs []string, where string, check codeCheck) ([]string, error) {
	unbuilt, owned := unbuiltCode(change.root, dirs, change.files)
	if len(unbuilt) == 0 || check != codeBuilt || len(unbuilt) < owned {
		return unbuilt, nil
	}
	return nil, NewValidationError(codeChangeAction,
		fmt.Sprintf("BUILD can't verify the %s changes in %s yet: %s. The build and test gates run no toolchain there that checks them",
			unbuiltLanguages(unbuilt), where, listPaths(unbuilt)),
		"Set Repo to the directory whose go.mod, package.json, Cargo.toml, requirements.txt, setup.py, pom.xml or build.gradle builds and tests them, or, if this project changes no code BUILD must build, say why on a No code change line\n\n"+codeChangeFormat)
}
