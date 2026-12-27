package testcontext

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCreateOnce(t *testing.T) {
	tc := New()
	t.Cleanup(func() { require.NoError(t, tc.Cleanup()) })
	require.Error(t, tc.Create("invalid"))
	require.NoDirExists(t, tc.BaseDir)

	results := make(chan error, 2)
	for range 2 {
		go func() { results <- tc.Create(AuthModeNone) }()
	}
	first, second := <-results, <-results
	require.NotEqual(t, first == nil, second == nil)
	require.DirExists(t, tc.HomeDir)
	require.DirExists(t, tc.StateDir)
	require.DirExists(t, tc.SessionsDir)
	require.NoError(t, os.WriteFile(tc.LockPath, []byte("busy"), 0600))
	require.Error(t, tc.Create(AuthModeEnv))
	require.FileExists(t, tc.LockPath)
}
