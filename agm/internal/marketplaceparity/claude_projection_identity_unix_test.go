//go:build darwin || linux

package marketplaceparity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// projectionTestAddShadowPlugin registers a neutral plugin named "shadow"
// rooted at ./shadow in both catalogues and returns that source directory.
func projectionTestAddShadowPlugin(t *testing.T, fixture projectionTestFixture) string {
	t.Helper()
	shadowRoot := filepath.Join(fixture.root, "shadow")
	if err := os.MkdirAll(shadowRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	const shadow = `{"name":"shadow","source":"./shadow","description":"Shadow","version":"0.1.0"}`
	projectionTestReplace(t, fixture.neutralPath, "\n  ],\n  \"harnesses\"", ",\n    "+shadow+"\n  ],\n  \"harnesses\"")
	projectionTestReplace(t, fixture.claudePath, "\n  ]\n}\n", ",\n    "+shadow+"\n  ]\n}\n")
	return shadowRoot
}

func projectionTestRequireIdentityRejection(t *testing.T, root string) {
	t.Helper()
	for _, operation := range []struct {
		name     string
		validate func(string) error
	}{
		{name: "ValidateCatalog", validate: ValidateCatalog},
		{name: "ValidateClaudeMarketplaceMirror", validate: ValidateClaudeMarketplaceMirror},
	} {
		err := operation.validate(root)
		if err == nil || !strings.Contains(err.Error(), "must not advertise Claude-only plugin identity") {
			t.Fatalf("%s() error = %v, want Claude-only identity rejection", operation.name, err)
		}
	}
}

// An intermediate noncanonical directory must not hide a canonical
// descendant. shadow/skills resolves only to ./bridge, which is not the
// canonical package, and a walk that does not descend through symlinked
// directories never sees bridge/write-spec pointing into spec-governance.
// validatePlugin follows the whole chain, so the scan must too.
func TestNeutralCatalogRejectsCanonicalAliasBehindIntermediateLink(t *testing.T) {
	fixture := newProjectionTestFixture(t)
	shadowRoot := projectionTestAddShadowPlugin(t, fixture)
	bridge := filepath.Join(fixture.root, "bridge")
	if err := os.MkdirAll(bridge, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "bridge"), filepath.Join(shadowRoot, "skills")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(
		filepath.Join("..", "spec-governance", "skills", "write-spec"),
		filepath.Join(bridge, "write-spec"),
	); err != nil {
		t.Fatal(err)
	}
	projectionTestRequireIdentityRejection(t, fixture.root)
}

// A symlinked directory cycle inside a neutral source must terminate the
// identity scan rather than loop, and must not by itself be a rejection.
func TestNeutralCanonicalIdentityScanToleratesDirectoryCycles(t *testing.T) {
	fixture := newProjectionTestFixture(t)
	shadowRoot := projectionTestAddShadowPlugin(t, fixture)
	if err := os.MkdirAll(filepath.Join(shadowRoot, "skills", "loop"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..", filepath.Join(shadowRoot, "skills", "loop", "up")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	canonical, err := filepath.EvalSymlinks(filepath.Join(fixture.root, "spec-governance"))
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(shadowRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := rejectNestedCanonicalAlias(canonical, resolved, PluginEntry{Name: "shadow"}); err != nil {
		t.Fatalf("rejectNestedCanonicalAlias() on a noncanonical cycle = %v, want nil", err)
	}
}

// On a case-insensitive volume a link spelled ../SPEC-GOVERNANCE/skills
// reaches the canonical skills, but EvalSymlinks may keep that spelling and a
// lexical containment test then treats the target as a sibling. Identity, not
// spelling, must decide.
func TestNeutralCatalogRejectsCaseAliasedNestedCanonicalLink(t *testing.T) {
	fixture := newProjectionTestFixture(t)
	if _, err := os.Stat(filepath.Join(fixture.root, "SPEC-GOVERNANCE")); err != nil {
		t.Skip("test volume uses case-sensitive lookup")
	}
	shadowRoot := projectionTestAddShadowPlugin(t, fixture)
	if err := os.Symlink(
		filepath.Join("..", "SPEC-GOVERNANCE", "skills"),
		filepath.Join(shadowRoot, "skills"),
	); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	projectionTestRequireIdentityRejection(t, fixture.root)
}

// MKT-14 forbids executables in the source-only package. A file at an
// approved reference path committed with an execute bit is still an
// executable, so the anchored snapshot must retain and reject the mode.
func TestSpecGovernanceProjectionRejectsExecutableModes(t *testing.T) {
	for _, mode := range []os.FileMode{0o755, 0o744, 0o654, 0o645} {
		t.Run(mode.String(), func(t *testing.T) {
			fixture := newProjectionTestFixture(t)
			if err := os.Chmod(fixture.referencePath, mode); err != nil {
				t.Fatal(err)
			}
			err := ValidateClaudeMarketplaceMirror(fixture.root)
			if err == nil || !strings.Contains(err.Error(), "executable") {
				t.Fatalf("ValidateClaudeMarketplaceMirror() error = %v, want executable-mode rejection", err)
			}
		})
	}
}
