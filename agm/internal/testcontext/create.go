package testcontext

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Create publishes a new environment only after setup succeeds.
// Use LoadNamed to reuse one, never recreate it over live state.
func (tc *TestContext) Create(mode AuthMode) error {
	return tc.createIn(canonicalEnvironmentRoot(), mode)
}

func (tc *TestContext) createIn(root string, mode AuthMode) (err error) {
	var host string
	if mode == AuthModeInherit {
		host, err = os.UserHomeDir()
		if err != nil {
			return err
		}
	}
	if filepath.Dir(tc.BaseDir) != root {
		return errors.New("cannot create in a retired test root")
	}
	if err := ensureOwnedEnvironmentRoot(root); err != nil {
		return err
	}
	if _, err := os.Lstat(tc.SocketPath); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("test socket path unavailable: %s", tc.SocketPath)
	}

	// Outside ListNamed's prefix, on the same filesystem as the final name.
	stage, err := os.MkdirTemp(root, ".creating-")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(stage))
		}
	}()
	for _, dir := range []string{tc.HomeDir, tc.StateDir, tc.SessionsDir} {
		if err := os.Mkdir(filepath.Join(stage, filepath.Base(dir)), 0700); err != nil {
			return err
		}
	}
	tmp := TestContext{HomeDir: filepath.Join(stage, filepath.Base(tc.HomeDir))}
	if err := tmp.ForwardAuth(host, mode); err != nil {
		return err
	}
	// A separate existence check leaves time for mkdir to claim the name.
	if err := publishEnvironment(stage, tc.BaseDir); err != nil {
		return &os.LinkError{Op: "publish", Old: stage, New: tc.BaseDir, Err: err}
	}
	tc.HostHome = tmp.HostHome
	return nil
}
