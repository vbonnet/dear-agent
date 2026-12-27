package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

const (
	shippedHook = "#!/bin/sh\necho first version\n"
	currentHook = "#!/bin/sh\necho second version\n"
)

// hookHost is a host whose global git configuration names a hooks folder, with a
// checkout of a repository that has shipped two versions of the hook.
type hookHost struct{ home, repo, installed string }

func newHookHost(t *testing.T) hookHost {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := gittest.InitRepo(t, filepath.Join(home, "src"))
	for _, version := range []string{shippedHook, currentHook} {
		writeFile(t, filepath.Join(repo, "scripts", "git-hooks", "post-merge"), version, 0o755)
		gittest.Run(t, repo, "add", ".")
		gittest.Run(t, repo, "commit", "-m", "hook")
	}
	// The sandbox gives its repositories a hooks folder of their own.
	gittest.Run(t, repo, "config", "--unset-all", "core.hooksPath")
	h := hookHost{home, repo, filepath.Join(home, ".config", "git", "hooks", "post-merge")}
	t.Setenv("HOME", home)
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	writeFile(t, filepath.Join(home, ".gitconfig"), "[core]\n\thooksPath = ~/.config/git/hooks\n", 0o600)
	h.chezmoiManages(t, "")
	t.Chdir(repo)
	return h
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// chezmoiManages puts a chezmoi on PATH that lists these paths.
func (h hookHost) chezmoiManages(t *testing.T, paths string) {
	t.Helper()
	bin := filepath.Join(h.home, "bin")
	writeFile(t, filepath.Join(bin, "chezmoi"), "#!/bin/sh\nprintf '%b' '"+paths+"'\n", 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func (h hookHost) run(t *testing.T, args ...string) int {
	t.Helper()
	code, _ := h.output(t, args...)
	return code
}

func (h hookHost) output(t *testing.T, args ...string) (code int, output string) {
	t.Helper()
	out, err := os.Create(filepath.Join(t.TempDir(), "output"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	code = run(args, out, out)
	text, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return code, string(text)
}

func requireHook(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("%s holds %q, want %q", path, got, want)
	}
}

// A fix to the hook reaches a host only when the copy that git runs is replaced.
// The usual host keeps its other hooks in its dotfiles, but not this one.
func TestRefresh_UpdatesACopyThatThisRepositoryShipped(t *testing.T) {
	for _, args := range [][]string{{"--refresh"}, nil} {
		h := newHookHost(t)
		h.chezmoiManages(t, `.config/git/hooks\n.config/git/hooks/pre-commit\n`)
		writeFile(t, h.installed, shippedHook, 0o644)

		if code := h.run(t, args...); code != 0 {
			t.Errorf("%v: exit code %d", args, code)
		}

		requireHook(t, h.installed, currentHook)
		if info, err := os.Stat(h.installed); err != nil {
			t.Error(err)
		} else if info.Mode().Perm() != 0o755 {
			t.Errorf("mode %v; git skips a hook that is not executable", info.Mode())
		}
	}
}

func TestRefresh_FindsTheHooksOfARepositoryWithoutAHooksPath(t *testing.T) {
	h := newHookHost(t)
	writeFile(t, filepath.Join(h.home, ".gitconfig"), "", 0o600)
	installed := filepath.Join(h.repo, ".git", "hooks", "post-merge")
	writeFile(t, installed, shippedHook, 0o755)

	if code := h.run(t, "--refresh"); code != 0 {
		t.Errorf("exit code %d", code)
	}

	requireHook(t, installed, currentHook)
	if _, err := os.Stat(h.installed); !os.IsNotExist(err) {
		t.Errorf("wrote a copy where git does not look: %v", err)
	}
}

// It runs unattended after every merge, so what it does not know stays.
func TestRefresh_LeavesWhatItDoesNotOwn(t *testing.T) {
	const composed = shippedHook + "echo and something of my own\n"
	tests := []struct {
		name    string
		arrange func(*testing.T, hookHost)
		want    string
	}{
		{"a hook with lines of the user's own", func(t *testing.T, h hookHost) {
			writeFile(t, h.installed, composed, 0o755)
		}, composed},
		{"a copy that the dotfiles hold", func(t *testing.T, h hookHost) {
			writeFile(t, h.installed, shippedHook, 0o755)
			h.chezmoiManages(t, `.config/git/hooks/post-merge\n`)
		}, shippedHook},
		{"a copy when chezmoi cannot be asked", func(t *testing.T, h hookHost) {
			writeFile(t, h.installed, shippedHook, 0o755)
			writeFile(t, filepath.Join(h.home, "bin", "chezmoi"), "#!/bin/sh\nexit 1\n", 0o755)
		}, shippedHook},
		{"a link to a file kept elsewhere", func(t *testing.T, h hookHost) {
			elsewhere := filepath.Join(h.home, "dotfiles", "post-merge")
			writeFile(t, elsewhere, shippedHook, 0o755)
			if err := os.MkdirAll(filepath.Dir(h.installed), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, h.installed); err != nil {
				t.Fatal(err)
			}
		}, shippedHook},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHookHost(t)
			tc.arrange(t, h)

			if code := h.run(t, "--refresh"); code != 0 {
				t.Errorf("exit code %d; a hook that stays must not fail the deploy", code)
			}

			requireHook(t, h.installed, tc.want)
		})
	}

	t.Run("a host without the hook", func(t *testing.T) {
		h := newHookHost(t)
		if code := h.run(t, "--refresh"); code != 0 {
			t.Errorf("exit code %d", code)
		}
		if _, err := os.Stat(h.installed); !os.IsNotExist(err) {
			t.Errorf("installed a hook that nobody asked for: %v", err)
		}
	})
}

// With a relative hooks path every checkout has hooks of its own. The deploy runs
// in a temporary checkout, which cannot tell whose hook ran.
func TestRefresh_SaysThatARelativeHooksPathIsNotItsToUpdate(t *testing.T) {
	h := newHookHost(t)
	writeFile(t, filepath.Join(h.home, ".gitconfig"), "[core]\n\thooksPath = custom-hooks\n", 0o600)
	installed := filepath.Join(h.repo, "custom-hooks", "post-merge")
	writeFile(t, installed, shippedHook, 0o755)
	temporary := filepath.Join(h.home, "build")
	gittest.Run(t, h.repo, "worktree", "add", "--detach", temporary)
	t.Chdir(temporary)

	code, output := h.output(t, "--refresh")

	if code != 0 || !strings.Contains(output, "make install-post-merge-hook") {
		t.Errorf("exit code %d; want advice on what to run, got:\n%s", code, output)
	}
	requireHook(t, installed, shippedHook)

	t.Chdir(h.repo)
	if code := h.run(t); code != 0 {
		t.Errorf("exit code %d for the advised command", code)
	}
	requireHook(t, installed, currentHook)
}

func TestInstall_RefusesToReplaceAHookOfTheUsersOwn(t *testing.T) {
	h := newHookHost(t)
	writeFile(t, h.installed, "#!/bin/sh\necho mine\n", 0o755)
	if code := h.run(t); code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}
	requireHook(t, h.installed, "#!/bin/sh\necho mine\n")
}

// The hook runs this target after a merge, which is what makes it update itself.
func TestDeploySyncRefreshesTheHook(t *testing.T) {
	if _, err := exec.LookPath("make"); err != nil {
		t.Skip("make not available")
	}
	recipe, err := exec.Command("make", "-n", "-C", filepath.Join("..", ".."), "dear-deploy-sync").CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, recipe)
	}
	if !strings.Contains(string(recipe), "./cmd/install-post-merge-hook --refresh") {
		t.Errorf("a merged fix to the hook does not reach the host:\n%s", recipe)
	}
}
