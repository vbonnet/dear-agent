package validator

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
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

// rootManifestPatterns name the dependency manifests and lock files whose
// contents decide what the build and tests run against. Only those at the code
// root are hashed: that is where the fixed build and test commands look.
var rootManifestPatterns = []string{
	"go.mod", "go.sum",
	"package.json", "package-lock.json",
	"Cargo.toml", "Cargo.lock",
	"pyproject.toml", "requirements*.txt",
	"pom.xml", "build.gradle*",
}

// findRootManifests returns the dependency manifests that exist as regular
// files directly in root.
func findRootManifests(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var manifests []string
	for _, entry := range entries {
		if !matchesRootManifest(entry.Name()) {
			continue
		}
		path := filepath.Join(root, entry.Name())
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if info.Mode().IsRegular() {
			manifests = append(manifests, path)
		}
	}
	return manifests, nil
}

func matchesRootManifest(name string) bool {
	for _, pattern := range rootManifestPatterns {
		if ok, _ := filepath.Match(pattern, name); ok {
			return true
		}
	}
	return false
}

// calculateFilesHash returns the SHA-256 of Gate 9's inputs under root: the
// given code files plus the dependency manifests at root. Each file adds its
// slash-separated path relative to root, a NUL, its length in bytes, a NUL and
// its contents, in path order, so the hash changes when content moves between
// files, when a file is renamed, and when a dependency changes, and does not
// depend on the order the files were found in.
func calculateFilesHash(root string, codeFiles []string) (string, error) {
	manifests, err := findRootManifests(root)
	if err != nil {
		return "", err
	}

	byRel := make(map[string]string, len(codeFiles)+len(manifests))
	for _, path := range slices.Concat(codeFiles, manifests) {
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
	if _, err := io.CopyN(hasher, file, size); err != nil {
		return fmt.Errorf("hash %s: %w", path, err)
	}
	return nil
}
