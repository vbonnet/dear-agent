package validator

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
)

// codeVerificationHashVersion opens every Gate 9 input hash. Changing how the
// inputs are hashed changes this string, so a cache entry written by an older
// format can never match a new hash and gives one miss instead of a stale hit.
const codeVerificationHashVersion = "wayfinder-gate9-inputs-v2\x00"

// appendRegular appends path to inputs when it is a regular file, following a
// link to the file the build tool would read.
func appendRegular(inputs []string, path string) []string {
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		return append(inputs, path)
	}
	return inputs
}

// buildInputPatterns name the files other than source code that decide what the
// build and tests run and against what: dependency manifests, lock files,
// workspace definitions and build configuration. They count at any depth,
// because one command at the code root builds every workspace member.
var buildInputPatterns = []string{
	// Go
	"go.mod", "go.sum", "go.work", "go.work.sum",
	// JavaScript and TypeScript
	"package.json", "package-lock.json", "npm-shrinkwrap.json", "yarn.lock",
	"pnpm-lock.yaml", "pnpm-workspace.yaml", "turbo.json", "tsconfig*.json",
	".npmrc", ".pnpmfile.cjs", ".yarnrc", ".yarnrc.yml",
	// Rust
	"Cargo.toml", "Cargo.lock", "rust-toolchain", "rust-toolchain.toml",
	// Python
	"pyproject.toml", "requirements*.txt", "poetry.lock", "uv.lock",
	"Pipfile", "Pipfile.lock", "setup.cfg", "tox.ini", "pytest.ini",
	// Java
	"pom.xml", "build.gradle*", "settings.gradle*", "gradle.properties",
	"gradle-wrapper.properties",
	// C and C++, whose headers are not among the code files
	"Makefile", "makefile", "GNUmakefile", "*.mk", "CMakeLists.txt", "*.cmake",
	"*.h", "*.hpp",
}

// findBuildInputs returns the files under root that match buildInputPatterns,
// outside the directories that findCodeFiles skips too.
func findBuildInputs(root string) ([]string, error) {
	var inputs []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && skipsCodeDir(entry.Name()) {
				// The vendor tree is skipped, but its modules.txt is what
				// the go command checks it and go.mod against.
				if entry.Name() == "vendor" {
					inputs = appendRegular(inputs, filepath.Join(path, "modules.txt"))
				}
				return filepath.SkipDir
			}
			return nil
		}
		if !matchesBuildInput(entry.Name()) {
			return nil
		}
		// Follow a link to the file the build tool would read.
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			inputs = append(inputs, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return inputs, nil
}

func matchesBuildInput(name string) bool {
	for _, pattern := range buildInputPatterns {
		if ok, _ := filepath.Match(pattern, name); ok {
			return true
		}
	}
	return false
}

// currentInputHash finds the code files under root as they are now and returns
// their calculateFilesHash.
func currentInputHash(root string) (string, error) {
	codeFiles, err := findCodeFiles(root)
	if err != nil {
		return "", err
	}
	return calculateFilesHash(root, codeFiles)
}

// calculateFilesHash returns the SHA-256 of Gate 9's inputs under root: the
// given code files plus the build inputs in the tree. Each file adds its
// slash-separated path relative to root, a NUL, its length in bytes, a NUL and
// its contents, in path order, so the hash changes when content moves between
// files, when a file is renamed, and when a dependency changes, and does not
// depend on the order the files were found in.
func calculateFilesHash(root string, codeFiles []string) (string, error) {
	buildInputs, err := findBuildInputs(root)
	if err != nil {
		return "", err
	}

	byRel := make(map[string]string, len(codeFiles)+len(buildInputs))
	for _, path := range slices.Concat(codeFiles, buildInputs) {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return "", fmt.Errorf("hash %s: %w", path, err)
		}
		byRel[filepath.ToSlash(rel)] = path
	}
	hasher := sha256.New()
	_, _ = io.WriteString(hasher, codeVerificationHashVersion)
	for _, rel := range slices.Sorted(maps.Keys(byRel)) {
		if err := hashFileInto(hasher, rel, byRel[rel]); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// hashFileInto adds one framed file to hasher and closes the file before it
// returns, so hashing a large tree holds one descriptor at a time.
func hashFileInto(hasher hash.Hash, rel, path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()

	info, err := file.Stat()
	if err != nil {
		return err
	}
	size := info.Size()

	_, _ = io.WriteString(hasher, rel)
	_, _ = hasher.Write([]byte{0})
	_, _ = io.WriteString(hasher, strconv.FormatInt(size, 10))
	_, _ = hasher.Write([]byte{0})
	if err := hashExactly(hasher, file, size); err != nil {
		return fmt.Errorf("hash %s: %w", path, err)
	}
	return nil
}

// hashExactly adds content to hasher and fails unless it is size bytes long.
// The length is part of the hash, so a file that shrinks or grows while it is
// read must not produce one.
func hashExactly(hasher hash.Hash, content io.Reader, size int64) error {
	n, err := io.Copy(hasher, io.LimitReader(content, size+1))
	if err != nil {
		return err
	}
	if n != size {
		return errors.New("file size changed while it was read")
	}
	return nil
}
