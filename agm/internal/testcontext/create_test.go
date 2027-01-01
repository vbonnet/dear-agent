package testcontext

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCreateOnce(t *testing.T) {
	root := t.TempDir()
	tc := newWithRoot("live", root)
	create := func(mode AuthMode) error { return tc.createIn(root, mode) }
	checkRoot := func(want ...string) {
		t.Helper()
		entries, err := os.ReadDir(root)
		require.NoError(t, err)
		var paths []string
		for _, entry := range entries {
			paths = append(paths, filepath.Join(root, entry.Name()))
		}
		require.ElementsMatch(t, want, paths)
	}
	t.Setenv("HOME", "")
	require.Error(t, create(AuthModeInherit))
	checkRoot()
	require.Error(t, create("invalid"))
	checkRoot()

	require.NoError(t, os.WriteFile(tc.SocketPath, []byte("busy"), 0600))
	require.Error(t, create(AuthModeNone))
	checkRoot(tc.SocketPath)
	socket, err := os.ReadFile(tc.SocketPath)
	require.NoError(t, err)
	require.Equal(t, "busy", string(socket))
	require.NoError(t, os.Remove(tc.SocketPath))

	// An empty folder under the name is taken too.
	require.NoError(t, os.Mkdir(tc.BaseDir, 0700))
	require.ErrorIs(t, create(AuthModeNone), os.ErrExist)
	checkRoot(tc.BaseDir)
	require.NoError(t, os.Remove(tc.BaseDir))

	ready := make(chan struct{}, 2)
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			ready <- struct{}{}
			<-start
			results <- create(AuthModeNone)
		}()
	}
	<-ready
	<-ready
	close(start)
	first, second := <-results, <-results
	requireOneWinner(t, first, second)
	checkRoot(tc.BaseDir)
	require.DirExists(t, tc.HomeDir)
	require.DirExists(t, tc.StateDir)
	require.DirExists(t, tc.SessionsDir)
	require.NoError(t, os.WriteFile(tc.LockPath, []byte("busy"), 0600))
	require.Error(t, create(AuthModeEnv))
	require.FileExists(t, tc.LockPath)
	checkRoot(tc.BaseDir)
}

func requireOneWinner(t *testing.T, first, second error) {
	t.Helper()
	if first != nil {
		first, second = second, first
	}
	require.NoError(t, first)
	require.ErrorIs(t, second, os.ErrExist)
}

func TestPublishCannotReplaceConcurrentDirectory(t *testing.T) {
	for range 64 {
		root := t.TempDir()
		stage := filepath.Join(root, "ready")
		require.NoError(t, os.Mkdir(stage, 0700))
		require.NoError(t, os.Mkdir(filepath.Join(stage, "home"), 0700))
		name := filepath.Join(root, "claimed")
		start := make(chan struct{})
		ready := make(chan struct{})
		made := make(chan error, 1)
		go func() {
			close(ready)
			<-start
			made <- os.Mkdir(name, 0700)
		}()
		<-ready
		close(start)
		published := publishEnvironment(stage, name)
		requireOneWinner(t, published, <-made)
		if published == nil {
			require.DirExists(t, filepath.Join(name, "home"))
		} else {
			require.NoDirExists(t, filepath.Join(name, "home"))
			require.DirExists(t, filepath.Join(stage, "home"))
		}
	}
}

func TestCreatePublishesTheConfiguredHome(t *testing.T) {
	host := t.TempDir()
	t.Setenv("HOME", host)
	require.NoError(t, os.Mkdir(filepath.Join(host, ".claude"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(host, ".claude", "marker"), []byte("fixture"), 0600))
	root := t.TempDir()
	tc := newWithRoot("configured", root)
	tc.HomeDir = filepath.Join(tc.BaseDir, "isolated-home")
	require.NoError(t, tc.createIn(root, AuthModeInherit))
	require.Equal(t, host, tc.HostHome)
	got, err := os.ReadFile(filepath.Join(tc.HomeDir, ".claude", "marker"))
	require.NoError(t, err)
	require.Equal(t, "fixture", string(got))
}
