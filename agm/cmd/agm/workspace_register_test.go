package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vbonnet/dear-agent/pkg/workspace"
)

func TestRegisterWorkspacePreservesRecoveryCopy(t *testing.T) {
	for _, readOnly := range []bool{false, true} {
		name := "success"
		if readOnly {
			name = "publication refused"
		}
		t.Run(name, func(t *testing.T) {
			if readOnly && os.Geteuid() == 0 {
				t.Skip("root can write through directory permissions")
			}
			dir := t.TempDir()
			registry := filepath.Join(dir, "registry", "config.yaml")
			initial := &workspace.Config{Version: 1, Workspaces: []workspace.Workspace{{Name: "first", Root: dir, Enabled: true}}}
			require.NoError(t, workspace.SaveConfig(registry, initial))
			previous, err := os.ReadFile(registry)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(registry+".backup", []byte("recovery"), 0600))
			if readOnly {
				parent := filepath.Dir(registry)
				require.NoError(t, os.Chmod(parent, 0500))
				t.Cleanup(func() { require.NoError(t, os.Chmod(parent, 0700)) })
			}
			err = createWorkspaceRegistration(registry, initial, "second", filepath.Join(dir, "new"))
			if readOnly {
				require.Error(t, err)
				data, err := os.ReadFile(registry)
				require.NoError(t, err)
				require.Equal(t, previous, data)
			} else {
				require.NoError(t, err)
				published, err := workspace.LoadConfig(registry)
				require.NoError(t, err)
				require.Len(t, published.Workspaces, 2)
				require.Equal(t, "first", published.Workspaces[0].Name)
				require.Equal(t, "second", published.Workspaces[1].Name)
			}
			data, err := os.ReadFile(registry + ".backup")
			require.NoError(t, err)
			require.Equal(t, "recovery", string(data))
			entries, err := os.ReadDir(filepath.Dir(registry))
			require.NoError(t, err)
			require.Len(t, entries, 2, "unexpected file left by publication")
		})
	}
}
