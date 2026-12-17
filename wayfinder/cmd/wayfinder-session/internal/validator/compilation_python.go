package validator

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// pythonSources lists the project's Python modules, relative to projectDir, at
// any depth inside it. Gate 9's second build path skips compilation for Python,
// so a module that is missed here is never syntax-checked: a conventional
// src/package/*.py layout with no top-level modules used to pass BUILD without
// compiling anything.
//
// The walk stays inside the project boundary: symlinked directories are not
// followed, and hidden directories, bytecode caches, node_modules and virtual
// environments are skipped because they hold code the project does not own.
//
// The root itself is resolved first: WalkDir does not traverse a symlinked
// root, and an explicitly configured project directory may well be one.
func pythonSources(projectDir string) ([]string, error) {
	root, err := filepath.EvalSymlinks(projectDir)
	if err != nil {
		return nil, err
	}
	var files []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skipPythonDir(path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() && strings.HasSuffix(d.Name(), ".py") {
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}
			files = append(files, rel)
		}
		return nil
	})
	return files, err
}

// skipPythonDir reports whether a directory holds code the project does not own.
func skipPythonDir(path, name string) bool {
	switch {
	case strings.HasPrefix(name, "."), name == "__pycache__", name == "node_modules":
		return true
	}
	// Any virtual environment, whatever it is called, carries pyvenv.cfg.
	_, err := os.Stat(filepath.Join(path, "pyvenv.cfg"))
	return err == nil
}
