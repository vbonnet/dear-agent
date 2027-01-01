package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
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
	name     string
	id       string // host/owner/repo, never empty
	resolved string // gh repo set-default: "base", or another repository's name
}

type gitRemotes []gitRemote

// listRemotes returns the remotes that point at HOST/OWNER/REPO, which are the
// only ones gh looks at. Like gh, it reads the addresses git remote prints,
// after any url.*.insteadOf, and the fetch address before the push address.
func listRemotes(ctx context.Context, dir string) (gitRemotes, error) {
	out, err := gitOutput(ctx, dir, "remote", "-v")
	if err != nil {
		return nil, fmt.Errorf("listing the Git remotes: %w", err)
	}
	if out == "" {
		return nil, errors.New("no Git remotes configured")
	}
	var remotes gitRemotes
	for line := range strings.Lines(out) {
		name, address, _ := strings.Cut(line, "\t")
		if i := strings.LastIndex(address, " ("); i >= 0 {
			address = address[:i]
		}
		id := remoteID(address)
		if id == "" || slices.ContainsFunc(remotes, func(r gitRemote) bool { return r.name == name }) {
			continue
		}
		remotes = append(remotes, gitRemote{name: name, id: id, resolved: gitSetting(ctx, dir, "config", "--get", "remote."+name+".gh-resolved")})
	}
	if len(remotes) == 0 {
		return nil, errors.New("no Git remote here is a GitHub repository")
	}
	return remotes, nil
}

// base returns the remote gh opens the pull request in: the repository named
// by the caller, else the one set with gh repo set-default, else the first of
// upstream, github and origin, else the only remote there is. Unless the caller
// names a host too, only the remotes gh would use count.
func (r gitRemotes) base(repo string) (string, error) {
	if namesHost(repo) {
		return r.pointingAt(repo)
	}
	r, err := r.usable(strings.ToLower(os.Getenv("GH_HOST")))
	if err != nil {
		return "", err
	}
	if repo != "" {
		return r.pointingAt(repo)
	}
	for _, remote := range r {
		if remote.resolved == "base" {
			return remote.name, nil
		}
	}
	for _, remote := range r {
		if remote.resolved != "" {
			// gh stores OWNER/REPO here and means the remote's own host.
			host, _, _ := strings.Cut(remote.id, "/")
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

// usable drops the remotes on hosts gh skips. With GH_HOST those are all other
// hosts. Without it they are the hosts gh isn't signed in to, which only gh
// knows, so remotes on several hosts are an error.
func (r gitRemotes) usable(ghHost string) (gitRemotes, error) {
	var hosts []string
	kept := slices.DeleteFunc(slices.Clone(r), func(remote gitRemote) bool {
		host, _, _ := strings.Cut(remote.id, "/")
		if ghHost != "" && host != ghHost {
			return true
		}
		if !slices.Contains(hosts, host) {
			hosts = append(hosts, host)
		}
		return false
	})
	if len(hosts) == 0 {
		return nil, fmt.Errorf("no Git remote here is on GH_HOST %s", ghHost)
	}
	if len(hosts) > 1 {
		slices.Sort(hosts)
		return nil, fmt.Errorf("the Git remotes here are on %s, and gh uses only the hosts it is signed in to; set GH_HOST or pass --repo HOST/OWNER/REPO",
			strings.Join(hosts, " and "))
	}
	return kept, nil
}

// fork returns the remote for owner's copy of the repository that baseRemote
// points at. Another repository of the same owner doesn't count.
func (r gitRemotes) fork(baseRemote, owner string) (string, error) {
	i := slices.IndexFunc(r, func(remote gitRemote) bool { return remote.name == baseRemote })
	parts := strings.Split(r[i].id, "/")
	return r.pointingAt(parts[0] + "/" + owner + "/" + parts[len(parts)-1])
}

func (r gitRemotes) pointingAt(repo string) (string, error) {
	if id := repoID(repo); id != "" {
		for _, remote := range r {
			if remote.id == id {
				return remote.name, nil
			}
		}
	}
	return "", fmt.Errorf("no Git remote here points at %s", repo)
}

// namesHost reports whether a repository argument says which host it is on.
func namesHost(repo string) bool {
	return isAddress(repo) || strings.Count(repo, "/") == 2
}

// isAddress tells an address such as git@HOST:OWNER/REPO from OWNER/REPO.
func isAddress(repo string) bool {
	return strings.HasPrefix(repo, "git@") || strings.Contains(repo, "://")
}

// repoID turns a repository argument (OWNER/REPO, HOST/OWNER/REPO or an
// address) into host/owner/repo, or "" when it is none of these. A missing host
// means GH_HOST or github.com, as in gh.
func repoID(repo string) string {
	if isAddress(repo) {
		return remoteID(repo)
	}
	parts := strings.Split(repo, "/")
	if len(parts) == 2 {
		parts = slices.Insert(parts, 0, cmp.Or(os.Getenv("GH_HOST"), "github.com"))
	}
	return joinID(parts)
}

// remoteID turns the address of a Git remote into host/owner/repo. It returns
// "" for a local path and for anything else without a host, an owner and a name.
func remoteID(address string) string {
	if !strings.Contains(address, "://") {
		host, path, scp := strings.Cut(address, ":")
		if !scp || strings.ContainsAny(host, `/\`) {
			return ""
		}
		address = "ssh://" + host + "/" + strings.TrimPrefix(path, "/")
	}
	parsed, err := url.Parse(address)
	if err != nil || parsed.Scheme == "file" {
		return ""
	}
	return joinID(append([]string{parsed.Hostname()}, strings.Split(strings.Trim(parsed.Path, "/"), "/")...))
}

// joinID joins a host, an owner and a name, in lower case because GitHub
// ignores case.
func joinID(parts []string) string {
	if len(parts) != 3 || slices.Contains(parts, "") {
		return ""
	}
	id := strings.ToLower(strings.TrimSuffix(strings.Join(parts, "/"), ".git"))
	if host, rest, _ := strings.Cut(id, "/"); strings.HasSuffix(host, ".github.com") {
		return "github.com/" + rest // www and ssh
	}
	return id
}
