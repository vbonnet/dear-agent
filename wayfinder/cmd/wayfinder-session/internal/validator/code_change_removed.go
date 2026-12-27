package validator

import (
	"context"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// This file judges a deleted file. Nothing is left of it to build, so the
// question is whether the build that ran shows the rest works without it. It
// counts as built when the project that held it on the base side is built,
// while that directory is still a project of one of its languages; when it no
// longer is, the nearest project around it now answers for it, and when none
// is left, nothing is left to build. Judging it by the worktree instead would
// read a deleted cgo file as C++ once its Go files are gone, and a vendored
// file as unbuilt once modules.txt stops listing the package that was removed.

// baseTree is the set of paths the base commit holds, slash-separated from
// the top of the worktree.
type baseTree map[string]bool

// readBaseTree lists the files of commit base in the worktree at root. A base
// that cannot be read gives an empty tree, so deleted files fall back to the
// projects around them now.
func readBaseTree(root, base string) baseTree {
	tree := baseTree{}
	listed, err := failFirstGit(context.Background(), root, "ls-tree", "-r", "-z", "--name-only", "--full-tree", base)
	if err != nil {
		return tree
	}
	for file := range strings.SplitSeq(listed, "\x00") {
		if file != "" {
			tree[file] = true
		}
	}
	return tree
}

// hasManifest is hasManifest for the slash-separated directory dir in the
// base commit.
func (t baseTree) hasManifest(dir, language string) bool {
	inDir := func(name string) bool { return t[path.Join(dir, name)] }
	if slices.ContainsFunc(projectManifests[language], inDir) {
		return true
	}
	if language != "python" {
		return false
	}
	for file := range t {
		if path.Dir(file) == dir && isRequirementsFile(file) {
			return true
		}
	}
	return false
}

// holdsGo is holdsGo for the slash-separated directory dir in the base commit.
func (t baseTree) holdsGo(dir string) bool {
	for file := range t {
		if path.Dir(file) == dir && path.Ext(file) == ".go" {
			return true
		}
	}
	return false
}

// unbuiltRemoval judges the deleted file by the rule above against the builds
// in dirs, whose languages are built, and reports whether it counts as built.
// A file no toolchain reads, or whose projects are all gone, counts as built.
func unbuiltRemoval(root, repo string, base baseTree, built map[string][]string, dirs []string, file string) (unbuiltFile, bool) {
	language := fileLanguage(file)
	if language == "c++" && base.holdsGo(path.Dir(file)) {
		language = "go"
	}
	if language == "" {
		return unbuiltFile{}, true
	}
	owner, checkers, owned := nearestProject(repo, file, language, base.hasManifest)
	if owned {
		at := filepath.Join(root, filepath.FromSlash(owner))
		checkers = slices.DeleteFunc(checkers, func(l string) bool { return !hasManifest(at, l) })
	}
	if !owned || len(checkers) == 0 {
		if owner, checkers, owned = owningProject(root, repo, file, language); !owned {
			return unbuiltFile{}, true
		}
	}
	checked := slices.ContainsFunc(dirs, func(dir string) bool {
		at := worktreePath(root, dir)
		return within(owner, at) && within(at, file) && slices.ContainsFunc(checkers, func(checker string) bool {
			return slices.Contains(built[dir], checker)
		})
	})
	return unbuiltFile{file: file, language: language, owner: owner}, checked
}
