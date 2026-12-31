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
// build scripts the gates' toolchains read. Each maps to the language whose
// toolchain reads it, or to "" for a build script no one language owns.
var buildInputNames = map[string]string{
	"go.mod": "go", "go.sum": "go", "go.work": "go", "go.work.sum": "go",
	"package.json": "javascript", "package-lock.json": "javascript", "npm-shrinkwrap.json": "javascript",
	"yarn.lock": "javascript", "pnpm-lock.yaml": "javascript", "tsconfig.json": "javascript",
	"Cargo.toml": "rust", "Cargo.lock": "rust",
	"pyproject.toml": "python", "setup.py": "python", "setup.cfg": "python",
	"Pipfile": "python", "Pipfile.lock": "python", "poetry.lock": "python", "uv.lock": "python",
	"pom.xml": "java", "build.gradle": "java", "build.gradle.kts": "java",
	"settings.gradle": "java", "settings.gradle.kts": "java", "gradle.properties": "java",
	"Makefile": "", "GNUmakefile": "", "makefile": "", "CMakeLists.txt": "c++",
}

// documentationExtensions are prose formats. A change to them alone shows no
// code changed.
var documentationExtensions = []string{".md", ".markdown", ".mdx", ".rst", ".txt", ".adoc", ".asciidoc"}

// maxListedPaths is how many paths a message names before it counts the rest.
const maxListedPaths = 10

// isBuildInput reports whether a slash-separated path names a file that a
// build reads besides its source, such as go.mod, vendor/modules.txt or a
// requirements file.
func isBuildInput(file string) bool {
	_, known := buildInputNames[path.Base(file)]
	return known || isRequirementsFile(file) || isVendorManifest(file)
}

// isVendorManifest reports whether a path names a vendor/modules.txt, which
// the go command checks the vendor tree and go.mod against in every build of
// the module around it.
func isVendorManifest(file string) bool {
	return path.Base(file) == "modules.txt" && path.Base(path.Dir(file)) == "vendor"
}

// isRequirementsFile reports whether a path names a pip requirements file,
// such as requirements.txt or requirements-dev.txt.
func isRequirementsFile(file string) bool {
	name := path.Base(file)
	return strings.HasPrefix(name, "requirements") && strings.HasSuffix(name, ".txt")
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
