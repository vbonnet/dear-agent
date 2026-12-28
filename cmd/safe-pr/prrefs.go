package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/spf13/pflag"
)

// pullRequestRefs returns the local refs for the two sides of the pull request
// that gh pr create would open with these arguments, following the choices gh
// makes for the repository, base and head.
func pullRequestRefs(ctx context.Context, dir string, ghArgs []string) (base, head string, err error) {
	target, err := parsePRTarget(ghArgs)
	if err != nil {
		return "", "", err
	}
	remotes, err := listRemotes(ctx, dir)
	if err != nil {
		return "", "", err
	}
	baseRemote, err := remotes.base(cmp.Or(target.repo, os.Getenv("GH_REPO")))
	if err != nil {
		return "", "", err
	}

	head, headBranch := "HEAD", ""
	if target.head == "" {
		headBranch = gitSetting(ctx, dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	} else {
		owner, branch, qualified := strings.Cut(target.head, ":")
		headRemote := baseRemote
		if !qualified {
			branch = target.head
		} else if headRemote, err = remotes.fork(baseRemote, owner); err != nil {
			return "", "", err
		}
		// gh opens an explicit head as it stands on GitHub and pushes nothing,
		// so a local branch of the same name proves nothing about it.
		headBranch, head = branch, "refs/remotes/"+headRemote+"/"+branch
		if _, err := gitOutput(ctx, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", head); err != nil {
			return "", "", fmt.Errorf("%s isn't known here as a pushed branch; push it, or run git fetch %s", target.head, headRemote)
		}
	}

	if target.base == "" && headBranch != "" {
		target.base = gitSetting(ctx, dir, "config", "--get", "branch."+headBranch+".gh-merge-base")
	}
	if target.base == "" {
		prefix := "refs/remotes/" + baseRemote + "/"
		defaultRef := gitSetting(ctx, dir, "symbolic-ref", "--quiet", prefix+"HEAD")
		if defaultRef == "" {
			return "", "", fmt.Errorf("the default branch of %s isn't known here; pass --base, or run git remote set-head %s --auto", baseRemote, baseRemote)
		}
		target.base = strings.TrimPrefix(defaultRef, prefix)
	}
	return "refs/remotes/" + baseRemote + "/" + target.base, head, nil
}

// gitSetting returns what Git prints for an optional setting, or "" when there
// is none, as for the branch of a detached HEAD.
func gitSetting(ctx context.Context, dir string, args ...string) string {
	out, err := gitOutput(ctx, dir, args...)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

type prTarget struct {
	repo, base, head string
	draft            bool
}

// parsePRTarget reads the arguments meant for gh pr create with the flag
// library gh uses, so -B x, -Bx, -dBx and --base=x all mean the same here as
// they do there. A flag it doesn't know is an error.
func parsePRTarget(args []string) (prTarget, error) {
	var target prTarget
	flags := pflag.NewFlagSet("gh pr create", pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVarP(&target.repo, "repo", "R", "", "")
	flags.StringVarP(&target.base, "base", "B", "", "")
	flags.StringVarP(&target.head, "head", "H", "", "")
	for name, short := range map[string]string{
		"assignee": "a", "body": "b", "body-file": "F", "label": "l", "milestone": "m",
		"project": "p", "recover": "", "reviewer": "r", "template": "T", "title": "t",
	} {
		flags.StringP(name, short, "", "")
	}
	flags.BoolVarP(&target.draft, "draft", "d", false, "")
	for name, short := range map[string]string{
		"dry-run": "", "editor": "e", "fill": "f", "fill-first": "",
		"fill-verbose": "", "no-maintainer-edit": "", "web": "w",
	} {
		flags.BoolP(name, short, false, "")
	}
	if err := flags.Parse(args); err != nil {
		return prTarget{}, fmt.Errorf("reading the gh pr create arguments: %w", err)
	}
	return target, nil
}

type gitRemote struct {
	name, url string
	resolved  string // gh repo set-default: "base", or another repository's name
}

type gitRemotes []gitRemote

func listRemotes(ctx context.Context, dir string) (gitRemotes, error) {
	out, err := gitOutput(ctx, dir, "config", "-z", "--get-regexp", `^remote\..*\.(url|gh-resolved)$`)
	if err != nil {
		// git config --get-regexp exits 1 without a diagnostic when nothing matches.
		if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 1 {
			return nil, errors.New("no Git remotes configured")
		}
		return nil, fmt.Errorf("listing the Git remotes: %w", err)
	}
	var remotes gitRemotes
	for entry := range strings.SplitSeq(out, "\x00") {
		key, value, ok := strings.Cut(entry, "\n")
		if !ok {
			continue
		}
		key = strings.TrimPrefix(key, "remote.")
		dot := strings.LastIndex(key, ".")
		name, setting := key[:dot], key[dot+1:]
		i := slices.IndexFunc(remotes, func(r gitRemote) bool { return r.name == name })
		if i < 0 {
			i, remotes = len(remotes), append(remotes, gitRemote{name: name})
		}
		if setting == "gh-resolved" {
			remotes[i].resolved = value
		} else if remotes[i].url == "" {
			remotes[i].url = value
		}
	}
	return remotes, nil
}

// base returns the remote gh opens the pull request in: the repository named
// by the caller, else the one set with gh repo set-default, else the first of
// upstream, github and origin, else the only remote there is. Unless the caller
// names a repository, only the remotes gh would use count.
func (r gitRemotes) base(repo string) (string, error) {
	if repo != "" {
		return r.pointingAt(repo)
	}
	r, err := r.usable(strings.ToLower(os.Getenv("GH_HOST")))
	if err != nil {
		return "", err
	}
	for _, remote := range r {
		if remote.resolved == "base" {
			return remote.name, nil
		}
	}
	for _, remote := range r {
		if remote.resolved != "" {
			// gh stores OWNER/REPO here and means the remote's own host.
			host, _, _ := strings.Cut(repoID(remote.url), "/")
			_, name, valid := strings.Cut(repoID(remote.resolved), "/")
			if !valid {
				return "", fmt.Errorf("invalid remote.%s.gh-resolved: expected base or OWNER/REPO", remote.name)
			}
			return r.pointingAt(host + "/" + name)
		}
	}
	for _, name := range []string{"upstream", "github", "origin"} {
		if slices.ContainsFunc(r, func(remote gitRemote) bool { return remote.name == name }) {
			return name, nil
		}
	}
	if len(r) != 1 {
		return "", errors.New("several Git remotes could be the base repository; choose one with gh repo set-default")
	}
	return r[0].name, nil
}

// usable drops the remotes gh skips: those that name no HOST/OWNER/REPO, and
// with GH_HOST those on another host. Without GH_HOST, gh skips hosts it isn't
// signed in to. Only gh knows which those are, so several hosts are an error.
func (r gitRemotes) usable(ghHost string) (gitRemotes, error) {
	var hosts []string
	kept := slices.DeleteFunc(slices.Clone(r), func(remote gitRemote) bool {
		host, _, valid := strings.Cut(repoID(remote.url), "/")
		if !valid || ghHost != "" && host != ghHost {
			return true
		}
		if !slices.Contains(hosts, host) {
			hosts = append(hosts, host)
		}
		return false
	})
	switch {
	case len(hosts) > 1:
		slices.Sort(hosts)
		return nil, fmt.Errorf("the Git remotes here are on %s, and gh uses only the hosts it is signed in to; set GH_HOST or pass --repo",
			strings.Join(hosts, " and "))
	case len(hosts) == 0 && ghHost != "":
		return nil, fmt.Errorf("no Git remote here is on GH_HOST %s", ghHost)
	case len(hosts) == 0:
		return nil, errors.New("no Git remote here is a GitHub repository")
	}
	return kept, nil
}

// fork returns the remote for owner's copy of the repository that baseRemote
// points at. Another repository of the same owner doesn't count.
func (r gitRemotes) fork(baseRemote, owner string) (string, error) {
	i := slices.IndexFunc(r, func(remote gitRemote) bool { return remote.name == baseRemote })
	parts := strings.Split(repoID(r[i].url), "/")
	return r.pointingAt(parts[0] + "/" + owner + "/" + parts[len(parts)-1])
}

func (r gitRemotes) pointingAt(repo string) (string, error) {
	if id := repoID(repo); id != "" {
		for _, remote := range r {
			if repoID(remote.url) == id {
				return remote.name, nil
			}
		}
	}
	return "", fmt.Errorf("no Git remote here points at %s", repo)
}

// repoID turns OWNER/REPO, HOST/OWNER/REPO or a remote URL into
// host/owner/repo, in lower case because GitHub ignores case. It returns ""
// for anything else. A missing host means GH_HOST or github.com, as in gh.
func repoID(repo string) string {
	repo = strings.ToLower(repo)
	if _, rest, isURL := strings.Cut(repo, "://"); isURL {
		repo = rest
	} else {
		repo = strings.Replace(repo, ":", "/", 1) // git@host:owner/repo
	}
	parts := strings.Split(strings.TrimSuffix(repo, "/"), "/")
	if len(parts) == 2 {
		parts = slices.Insert(parts, 0, strings.ToLower(cmp.Or(os.Getenv("GH_HOST"), "github.com")))
	}
	if len(parts) != 3 || slices.Contains(parts, "") {
		return ""
	}
	host := parts[0][strings.LastIndex(parts[0], "@")+1:]
	host, _, _ = strings.Cut(host, ":")
	if strings.HasSuffix(host, ".github.com") {
		host = "github.com" // www and ssh
	}
	return host + "/" + parts[1] + "/" + strings.TrimSuffix(parts[2], ".git")
}
