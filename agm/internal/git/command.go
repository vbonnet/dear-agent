package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// gitCommand is how this package starts git: on the repository of dir, whatever
// repository the environment names.
func gitCommand(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = withoutRepository(os.Environ())
	return cmd
}

// repositoryVariables say which repository git works on, whatever folder it is
// given. Git sets some of them for its hooks, and a sweep is started by one.
// The list is that of `git rev-parse --local-env-vars`, less the ones that carry
// settings and no path.
var repositoryVariables = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_PREFIX",
	"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_NAMESPACE",
	"GIT_GRAFT_FILE", "GIT_SHALLOW_FILE", "GIT_NO_REPLACE_OBJECTS", "GIT_REPLACE_REF_BASE",
	"GIT_INTERNAL_SUPER_PREFIX", "GIT_IMPLICIT_WORK_TREE",
}

func withoutRepository(environ []string) []string {
	return slices.DeleteFunc(slices.Clone(environ), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(repositoryVariables, name)
	})
}

// ForgetInheritedRepository makes every git command of this process work on the
// repository of the folder it is given. A command that visits many repositories
// calls it before the first one.
func ForgetInheritedRepository() error {
	var errs []error
	for _, name := range repositoryVariables {
		errs = append(errs, os.Unsetenv(name))
	}
	return errors.Join(errs...)
}
