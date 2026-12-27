package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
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
		target.base = cmp.Or(strings.TrimPrefix(defaultRef, prefix), "main")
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

type prTarget struct{ repo, base, head string }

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
	for name, short := range map[string]string{
		"draft": "d", "dry-run": "", "editor": "e", "fill": "f", "fill-first": "",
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
// upstream, github and origin.
func (r gitRemotes) base(repo string) (string, error) {
	if repo == "" {
		for _, remote := range r {
			if remote.resolved == "base" {
				return remote.name, nil
			}
			repo = cmp.Or(repo, remote.resolved)
		}
	}
	if repo != "" {
		owner, name := ownerAndName(repo)
		for _, remote := range r {
			if o, n := ownerAndName(remote.url); o == owner && n == name {
				return remote.name, nil
			}
		}
		return "", fmt.Errorf("no Git remote here points at %s", repo)
	}
	for _, name := range []string{"upstream", "github"} {
		if slices.ContainsFunc(r, func(remote gitRemote) bool { return remote.name == name }) {
			return name, nil
		}
	}
	return "origin", nil
}

// fork returns the remote for owner's copy of the repository that baseRemote
// points at. Another repository of the same owner doesn't count.
func (r gitRemotes) fork(baseRemote, owner string) (string, error) {
	i := slices.IndexFunc(r, func(remote gitRemote) bool { return remote.name == baseRemote })
	if i < 0 {
		return "", fmt.Errorf("there is no Git remote named %s", baseRemote)
	}
	_, name := ownerAndName(r[i].url)
	return r.base(owner + "/" + name)
}

// ownerAndName reads the last two parts of OWNER/REPO, HOST/OWNER/REPO or a
// remote URL, in lower case, because GitHub ignores case.
func ownerAndName(repo string) (owner, name string) {
	parts := strings.FieldsFunc(strings.ToLower(repo), func(r rune) bool { return r == '/' || r == ':' })
	if len(parts) < 2 {
		return "", ""
	}
	return parts[len(parts)-2], strings.TrimSuffix(parts[len(parts)-1], ".git")
}
