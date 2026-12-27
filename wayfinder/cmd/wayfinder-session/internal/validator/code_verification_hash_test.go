package validator

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// writeGate9Tree writes files (relative path -> content) under a new temp
// directory and returns the directory and the absolute paths of the files, in
// no particular order.
func writeGate9Tree(t *testing.T, files map[string]string) (string, []string) {
	t.Helper()
	root := t.TempDir()
	writeTree(t, root, files)
	paths := make([]string, 0, len(files))
	for rel := range files {
		paths = append(paths, filepath.Join(root, filepath.FromSlash(rel)))
	}
	return root, paths
}

func mustHash(t *testing.T, root string, files []string) string {
	t.Helper()
	h, err := calculateFilesHash(root, files)
	if err != nil {
		t.Fatalf("calculateFilesHash(%s): %v", root, err)
	}
	return h
}

// TestGate9HashFramesEachFile pins that the hash sees file boundaries and
// names. Before, it hashed the raw bytes of every file back to back, so moving
// bytes from one file to the next, or renaming a file, gave the same hash and
// let Gate 9 reuse a pass for code it never built.
func TestGate9HashFramesEachFile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		before map[string]string
		after  map[string]string
	}{
		{
			name:   "content moves across a file boundary",
			before: map[string]string{"x.go": "ab", "y.go": "c"},
			after:  map[string]string{"x.go": "a", "y.go": "bc"},
		},
		{
			name:   "file is renamed",
			before: map[string]string{"old.go": "package p\n"},
			after:  map[string]string{"new.go": "package p\n"},
		},
		{
			name:   "file moves to another directory",
			before: map[string]string{"a/f.go": "package a\n"},
			after:  map[string]string{"b/f.go": "package a\n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			beforeRoot, beforeFiles := writeGate9Tree(t, tt.before)
			afterRoot, afterFiles := writeGate9Tree(t, tt.after)
			if mustHash(t, beforeRoot, beforeFiles) == mustHash(t, afterRoot, afterFiles) {
				t.Errorf("hash of %v equals hash of %v; Gate 9 would reuse a stale pass", tt.before, tt.after)
			}
		})
	}
}

// TestGate9HashIsIndependentOfDiscoveryOrder pins the stable order: the same
// tree must give the same hash however its files were listed, or the cache
// would miss for no reason.
func TestGate9HashIsIndependentOfDiscoveryOrder(t *testing.T) {
	t.Parallel()

	root, _ := writeGate9Tree(t, map[string]string{"a.go": "A", "b.go": "B", "sub/c.go": "C"})
	a, b, c := filepath.Join(root, "a.go"), filepath.Join(root, "b.go"), filepath.Join(root, "sub", "c.go")

	if mustHash(t, root, []string{a, b, c}) != mustHash(t, root, []string{c, a, b}) {
		t.Error("hash depends on the order the files were listed in")
	}
}

// TestGate9HashCoversRootManifests pins that a dependency change is a new
// input. Before, only source files were hashed, so editing go.mod or a lock
// file left the hash unchanged and Gate 9 skipped the build and tests that
// would have run against the new dependencies.
func TestGate9HashCoversRootManifests(t *testing.T) {
	t.Parallel()

	for _, manifest := range []string{
		"go.mod", "go.sum", "package.json", "package-lock.json", "Cargo.toml", "Cargo.lock",
		"pyproject.toml", "requirements.txt", "requirements-dev.txt", "pom.xml", "build.gradle", "build.gradle.kts",
	} {
		t.Run(manifest, func(t *testing.T) {
			t.Parallel()
			root, _ := writeGate9Tree(t, map[string]string{"main.go": "package main\n", manifest: "v1\n"})
			codeFiles := []string{filepath.Join(root, "main.go")}
			before := mustHash(t, root, codeFiles)

			mustWrite(t, filepath.Join(root, manifest), "v2\n")
			if mustHash(t, root, codeFiles) == before {
				t.Errorf("changing %s at the code root left the Gate 9 hash unchanged", manifest)
			}
		})
	}

	t.Run("adding a manifest", func(t *testing.T) {
		t.Parallel()
		root, files := writeGate9Tree(t, map[string]string{"main.go": "package main\n"})
		before := mustHash(t, root, files)

		mustWrite(t, filepath.Join(root, "go.sum"), "example.com/m v1.0.0 h1:x\n")
		if mustHash(t, root, files) == before {
			t.Error("adding go.sum at the code root left the Gate 9 hash unchanged")
		}
	})
}

// TestGate9HashCoversWorkspaceBuildInputs pins that a workspace member's own
// manifest, and the files that define or configure the workspace, are inputs
// too: the one build command at the root reads them all.
func TestGate9HashCoversWorkspaceBuildInputs(t *testing.T) {
	t.Parallel()

	for _, input := range []string{
		"modules/api/go.mod", "go.work", "packages/client/package.json", "pnpm-workspace.yaml", "yarn.lock",
		"packages/client/tsconfig.json", "crates/core/Cargo.toml", "rust-toolchain.toml", "services/api/pyproject.toml",
		"api/pom.xml", "settings.gradle.kts", "Makefile", "src/include/api.h",
		".npmrc", "packages/client/.pnpmfile.cjs",
	} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()
			root, _ := writeGate9Tree(t, map[string]string{"main.go": "package main\n", input: "v1\n"})
			codeFiles := []string{filepath.Join(root, "main.go")}
			before := mustHash(t, root, codeFiles)

			path := filepath.Join(root, filepath.FromSlash(input))
			mustWrite(t, path, "v2\n")
			if mustHash(t, root, codeFiles) == before {
				t.Errorf("changing %s left the Gate 9 hash unchanged", input)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if mustHash(t, root, codeFiles) == before {
				t.Errorf("removing %s left the Gate 9 hash unchanged", input)
			}
		})
	}

	t.Run("dependency and hidden directories are left out", func(t *testing.T) {
		t.Parallel()
		root, _ := writeGate9Tree(t, map[string]string{"main.go": "package main\n"})
		codeFiles := []string{filepath.Join(root, "main.go")}
		before := mustHash(t, root, codeFiles)
		writeTree(t, root, map[string]string{
			"node_modules/left-pad/package.json": "{}\n",
			"vendor/example.com/m/go.mod":        "module m\n",
			".wayfinder-cache/package.json":      "{}\n",
		})
		if mustHash(t, root, codeFiles) != before {
			t.Error("a file the code search skips changed the Gate 9 hash")
		}
	})
}

// TestGate9FindsCodeInHiddenProjectRoot pins that the rule for skipping hidden
// directories is about what is inside the project. A session in a worktree
// such as .worktree used to find no code and skip the build and tests.
func TestGate9FindsCodeInHiddenProjectRoot(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), ".worktree")
	writeTree(t, root, map[string]string{"main.go": "package main\n", ".cache/gen.go": "package gen\n"})
	got, err := findCodeFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{filepath.Join(root, "main.go")}; !slices.Equal(got, want) {
		t.Errorf("findCodeFiles(%s) = %v, want %v", root, got, want)
	}
}

// TestGate9HashRejectsAFileThatChangesSize pins that content which is not the
// length already written to the hash gives an error, and so no cache entry.
func TestGate9HashRejectsAFileThatChangesSize(t *testing.T) {
	t.Parallel()

	for content, wantErr := range map[string]bool{"abc": false, "ab": true, "abcd": true} {
		if err := hashExactly(sha256.New(), strings.NewReader(content), 3); (err != nil) != wantErr {
			t.Errorf("hashExactly(%q, 3) error = %v, want error %v", content, err, wantErr)
		}
	}
}

// TestGate9CachesOnlyAnUnchangedTree runs the real gate on a Go module. A pass
// is reused while nothing changes. A pass whose own tests wrote a source file
// is not stored, even if that file is gone by the next run, because the tree
// that was tested is not the tree that was hashed.
func TestGate9CachesOnlyAnUnchangedTree(t *testing.T) {
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOWORK", "off")
	const plainTest = "package m\n\nimport \"testing\"\n\nfunc TestM(t *testing.T) {}\n"
	const generatingTest = "package m\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestM(t *testing.T) {\n" +
		"\tif err := os.WriteFile(\"generated.go\", []byte(\"package m\\n\"), 0o600); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n"

	for _, tc := range []struct {
		name, test string
		wantHit    bool
	}{
		{"tests leave the tree alone", plainTest, true},
		{"tests write a source file", generatingTest, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, _ := writeGate9Tree(t, map[string]string{
				"go.mod": "module m\n\ngo 1.24\n", "m.go": "package m\n", "m_test.go": tc.test,
			})
			ledger := &GateLedger{}
			if err := validateCodeDeliverables("BUILD", root, inDir(root), ledger); err != nil {
				t.Fatalf("Gate 9 refused a passing module: %v", err)
			}
			if err := os.Remove(filepath.Join(root, "generated.go")); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			codeFiles, err := findCodeFiles(root)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, hit := checkCodeVerificationCache(root, root, codeFiles); hit != tc.wantHit {
				t.Errorf("cache hit after the run = %v, want %v", hit, tc.wantHit)
			}
		})
	}
}

// TestGate9CacheMissesAfterManifestChange runs the cache round trip a BUILD
// completion takes: a stored pass is reused while nothing changes, and a
// dependency change at the code root makes the next run verify again.
func TestGate9CacheMissesAfterManifestChange(t *testing.T) {
	t.Parallel()

	root, _ := writeGate9Tree(t, map[string]string{"main.go": "package main\n", "go.mod": "module m\n\ngo 1.24\n"})
	codeFiles := []string{filepath.Join(root, "main.go")}

	_, inputHash, hit := checkCodeVerificationCache(root, root, codeFiles)
	if hit || inputHash == "" {
		t.Fatalf("first check = (hit %v, hash %q), want a miss that returns the input hash", hit, inputHash)
	}
	if inputHash != mustHash(t, root, codeFiles) {
		t.Fatalf("returned hash %q is not the hash of the inputs", inputHash)
	}
	storePass(t, root, inputHash, time.Now())

	if _, _, hit := checkCodeVerificationCache(root, root, codeFiles); !hit {
		t.Fatal("unchanged inputs after a stored pass = miss, want a hit")
	}

	mustWrite(t, filepath.Join(root, "go.mod"), "module m\n\ngo 1.24\n\nrequire example.com/dep v1.2.3\n")
	if _, _, hit := checkCodeVerificationCache(root, root, codeFiles); hit {
		t.Error("a go.mod change after a stored pass = hit, want a miss so the build and tests run again")
	}
}

// TestGate9CacheMissesOnOldFormatEntry pins the format bump: an entry written
// by the old hash, raw file bytes back to back, must miss once instead of
// matching by accident or being trusted as current.
func TestGate9CacheMissesOnOldFormatEntry(t *testing.T) {
	t.Parallel()

	root, files := writeGate9Tree(t, map[string]string{"main.go": "package main\n"})
	old := sha256.New()
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		old.Write(data)
	}
	storePass(t, root, hex.EncodeToString(old.Sum(nil)), time.Now())

	if _, _, hit := checkCodeVerificationCache(root, root, files); hit {
		t.Error("an entry hashed in the old format = hit, want a miss")
	}
}

// storePass writes a passing Gate 9 cache entry the way the gate does.
func storePass(t *testing.T, projectDir, sourceHash string, at time.Time) {
	t.Helper()
	entry := &CodeVerificationCache{
		BeadID:          codeVerificationCacheID,
		SourceHash:      sourceHash,
		BuildPassed:     true,
		TestPassed:      true,
		ArtifactsPassed: true,
		LastVerified:    at,
	}
	if err := updateCodeVerificationCache(projectDir, entry); err != nil {
		t.Fatalf("store cache entry: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(projectDir, ".wayfinder-cache", "code-verification", codeVerificationCacheID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	if _, ok := stored["test_hash"]; ok {
		t.Error("cache entry still carries test_hash; one hash covers every input")
	}
}
