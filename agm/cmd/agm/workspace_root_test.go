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

func TestWorkspaceRootValidationUsesResolvedParent(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "link")
	actual := filepath.Join(dir, "other")
	nested := filepath.Join(actual, "nested")
	require.NoError(t, os.MkdirAll(nested, 0700))
	require.NoError(t, os.Symlink(nested, link))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sample"), nil, 0600))
	// filepath.Join would discard the link before the OS can resolve it.
	candidate := link + "/../sample/"
	require.NoError(t, validateWorkspaceRoot(candidate))
	require.NoFileExists(t, filepath.Join(actual, "sample"))
	t.Run("read only parent", func(t *testing.T) {
		require.NoError(t, os.Chmod(actual, 0500))
		t.Cleanup(func() { require.NoError(t, os.Chmod(actual, 0700)) })
		// Some filesystems and privileged users can still create files here.
		probe := filepath.Join(actual, "permission-check")
		err := os.WriteFile(probe, nil, 0600)
		if err == nil {
			require.NoError(t, os.Remove(probe))
			t.Skip("directory permissions do not restrict creation on this host")
		}
		require.ErrorIs(t, err, os.ErrPermission)
		require.Error(t, validateWorkspaceRoot(candidate))
	})
}
