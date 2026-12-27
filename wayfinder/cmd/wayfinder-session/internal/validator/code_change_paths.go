package validator

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// This file says which changed paths show that code changed. A commit that
// touches only a README is not an implementation, even in a repository full
// of code, so the code-change check looks at what the change itself touched.

// buildInputNames are files that change what a build or test run does without
// being source code: module and package manifests, their lock files, and the
// build scripts the gates' toolchains read.
var buildInputNames = map[string]bool{
	"go.mod": true, "go.sum": true, "go.work": true, "go.work.sum": true,
	"package.json": true, "package-lock.json": true, "npm-shrinkwrap.json": true,
	"yarn.lock": true, "pnpm-lock.yaml": true, "tsconfig.json": true,
	"Cargo.toml": true, "Cargo.lock": true,
	"pyproject.toml": true, "setup.py": true, "setup.cfg": true,
	"Pipfile": true, "Pipfile.lock": true, "poetry.lock": true, "uv.lock": true,
	"pom.xml": true, "build.gradle": true, "build.gradle.kts": true,
	"settings.gradle": true, "settings.gradle.kts": true, "gradle.properties": true,
	"Makefile": true, "GNUmakefile": true, "makefile": true, "CMakeLists.txt": true,
}

// documentationExtensions are prose formats. A change to them alone shows no
// code changed.
var documentationExtensions = []string{".md", ".markdown", ".mdx", ".rst", ".txt", ".adoc", ".asciidoc"}

// maxListedPaths is how many paths a message names before it counts the rest.
const maxListedPaths = 10

// isBuildInput reports whether a slash-separated path names a file that a
// build reads besides its source, such as go.mod or a requirements file.
func isBuildInput(file string) bool {
	name := path.Base(file)
	return buildInputNames[name] || (strings.HasPrefix(name, "requirements") && strings.HasSuffix(name, ".txt"))
}

// isDocumentation reports whether a path is prose and nothing a build reads.
// A file under a testdata directory is never prose: tests read it, whatever
// its extension.
func isDocumentation(file string) bool {
	return !isBuildInput(file) && !isTestdata(file) && slices.Contains(documentationExtensions, strings.ToLower(path.Ext(file)))
}

// isChangedCode reports whether a changed path is source or test code the
// build and test gates recognise, or a build input.
func isChangedCode(file string) bool { return isCodeFile(file) || isBuildInput(file) }

// requireCodeInChange requires the change to touch code. A code project needs
// a source, test, or build file among its changed paths. Infrastructure is
// often configuration the gates have no toolchain for, so it needs only a path
// that is not documentation.
func requireCodeInChange(change codeChange, where string, check codeCheck) error {
	counts := isChangedCode
	if check == codeChanged {
		counts = func(file string) bool { return !isDocumentation(file) }
	}
	if slices.ContainsFunc(change.files, counts) {
		return nil
	}
	what := "no source, test or build file"
	if !slices.ContainsFunc(change.files, func(file string) bool { return !isDocumentation(file) }) {
		what = "only documentation"
	}
	return NewValidationError(codeChangeAction,
		fmt.Sprintf("the change in %s (%.12s..%.12s) changes %s: %s", where, change.base, change.head, what, listPaths(change.files)),
		"Commit the code change, or, if this project changes no code, say why on a No code change line\n\n"+codeChangeFormat)
}

// listPaths joins paths for a message, naming at most maxListedPaths.
func listPaths(files []string) string {
	if len(files) <= maxListedPaths {
		return strings.Join(files, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(files[:maxListedPaths], ", "), len(files)-maxListedPaths)
}

// uncommittedBuildInputs keeps the uncommitted paths, from the top of the
// worktree, that could make the build and tests run something other than the
// commit. That is every path but two kinds. The session's own Wayfinder files
// change while BUILD is completed and no build reads them. Prose is let
// through so that a note being written does not hold BUILD up; a Markdown or
// text file a build embeds is the one input this misses, which is why a file
// under testdata is never prose. Everything else counts, because which files
// a build reads is not knowable from a name: an ancestor go.mod, a sibling
// package, a fixture, an embedded asset or a deployment file can each change
// what the build and tests do.
func uncommittedBuildInputs(paths []string, isSessionDocument func(string) bool) []string {
	return slices.DeleteFunc(paths, func(file string) bool {
		return isSessionDocument(file) || isDocumentation(file)
	})
}
