package git

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/vbonnet/dear-agent/internal/gittest"
)

// Git removes ignored files together with a worktree, without a word. These are
// the ones that nothing would bring back.
func TestIgnoredFileToKeep(t *testing.T) {
	for name, tc := range map[string]struct {
		files map[string]string
		want  string
	}{
		"settings":                        {map[string]string{".env": "A=b"}, ".env"},
		"settings beside build output":    {map[string]string{"bin/tool": "x", "sub/.env": "A=b"}, "sub/.env"},
		"state of real infrastructure":    {map[string]string{"infra/terraform.tfstate": "{}"}, "infra/terraform.tfstate"},
		"a note nobody committed":         {map[string]string{"notes.private": "x"}, "notes.private"},
		"a name that git would quote":     {map[string]string{"é.private": "x"}, "é.private"},
		"settings in a folder of builds":  {map[string]string{"build/.env": "A=b"}, "build/.env"},
		"state in a folder of builds":     {map[string]string{"dist/terraform.tfstate": "{}"}, "dist/terraform.tfstate"},
		"what an install or a build made": {map[string]string{"node_modules/p/.env": "x", "bin/tool": "x", "run.log": "x", "a.private": "\x7fELF\x02"}, ""},
		"what the system made":            {map[string]string{".DS_Store": "x", "sub/.DS_Store": "x"}, ""},
		"an untracked file":               {map[string]string{"new.txt": "x"}, ""},
		"nothing":                         {nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			repo := t.TempDir()
			initTestRepo(t, repo)
			commitFile(t, repo, ".gitignore", ".env\n*.tfstate\n*.private\n*.log\n.DS_Store\nnode_modules/\nbin/\nbuild/\ndist/\n", "ignore")
			wt := filepath.Join(t.TempDir(), "wt")
			if out, err := gittest.Command(t, repo, "worktree", "add", "-b", "feature", wt).CombinedOutput(); err != nil {
				t.Fatalf("worktree add: %v\n%s", err, out)
			}
			for path, content := range tc.files {
				full := filepath.Join(wt, path)
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := IgnoredFileToKeep(wt); err != nil || got != tc.want {
				t.Errorf("IgnoredFileToKeep = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestIgnoredFileToKeep_KeepsARepositoryInAnIgnoredFolder(t *testing.T) {
	repo := t.TempDir()
	initTestRepo(t, repo)
	commitFile(t, repo, ".gitignore", "clones/\n", "ignore")
	initTestRepo(t, filepath.Join(repo, "clones", "other"))
	if got, err := IgnoredFileToKeep(repo); err != nil || got != "clones/other/" {
		t.Errorf("IgnoredFileToKeep = %q, %v; want the repository inside", got, err)
	}
}

func TestIgnoredFileToKeep_FailsWhenGitCannotAnswer(t *testing.T) {
	if got, err := IgnoredFileToKeep(t.TempDir()); err == nil {
		t.Errorf("IgnoredFileToKeep = %q, nil; want an error outside a repository", got)
	}
}
