package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWorkspaceRootValidationPreservesNeighbors(t *testing.T) {
	for _, kind := range []string{"file", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			parent := t.TempDir()
			pending := filepath.Join(parent, "sample")
			neighbor := filepath.Join(parent, ".agm-test-sample")
			original := neighbor
			if kind == "symlink" {
				original = filepath.Join(parent, "important")
				require.NoError(t, os.Symlink(original, neighbor))
			}
			require.NoError(t, os.WriteFile(original, []byte("keep"), 0600))
			before, err := os.ReadDir(parent)
			require.NoError(t, err)
			require.NoError(t, validateWorkspaceRoot(pending))
			data, err := os.ReadFile(neighbor)
			require.NoError(t, err)
			require.Equal(t, "keep", string(data))
			if kind == "symlink" {
				target, err := os.Readlink(neighbor)
				require.NoError(t, err)
				require.Equal(t, original, target)
			}
			after, err := os.ReadDir(parent)
			require.NoError(t, err)
			require.Len(t, after, len(before), "validation left files or directories behind")
		})
	}
}

func TestWorkspaceRootValidationRequiresDirectory(t *testing.T) {
	parent := t.TempDir()
	require.NoError(t, validateWorkspaceRoot(parent))
	require.Error(t, validateWorkspaceRoot(""))
	require.Error(t, validateWorkspaceRoot("relative"))
	require.Error(t, validateWorkspaceRoot(filepath.Join(parent, "missing", "project")))
	existing := filepath.Join(parent, "file")
	require.NoError(t, os.WriteFile(existing, nil, 0600))
	require.Error(t, validateWorkspaceRoot(existing))
	link := filepath.Join(parent, "link")
	require.NoError(t, os.Symlink(parent, link))
	require.NoError(t, validateWorkspaceRoot(link))
	dangling := filepath.Join(parent, "dangling")
	require.NoError(t, os.Symlink("missing", dangling))
	require.Error(t, validateWorkspaceRoot(dangling))
	require.Error(t, validateWorkspaceRoot(dangling+string(filepath.Separator)))
	require.NoError(t, validateWorkspaceRoot(filepath.Join(parent, "new")+string(filepath.Separator)))
}
