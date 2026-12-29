package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/internal/safegit"
	"github.com/vbonnet/dear-agent/internal/safepr"
)

// githubCalls returns the gh commands that carry out req, in order. That is one
// `gh pr <verb>` where gh can reach GraphQL, and the REST equivalent in a cloud
// session. The Wayfinder trace, preflight, lock and audit around them are the
// same either way.
func githubCalls(ctx context.Context, req *safepr.Request, transaction *safepr.WorktreeTransaction) ([][]string, error) {
	stamped := req.StampedArgs()
	if !safegit.RESTOnlySession() {
		return [][]string{stamped}, nil
	}
	if err := checkCloudHost(); err != nil {
		return nil, err
	}
	read := func(name string, args ...string) (string, error) {
		return readLine(ctx, transaction, name, args...)
	}
	if req.Verb == "create" {
		return restCreateCalls(stamped[2:], read)
	}
	return restStateCalls(req.Verb, stamped[2:], read)
}

// checkCloudRequest refuses what a cloud session cannot carry out, before any
// other work starts. githubCalls goes on to ask GitHub, and does so right before
// the calls it returns are made.
func checkCloudRequest(ctx context.Context, req *safepr.Request) error {
	if !safegit.RESTOnlySession() {
		return nil
	}
	if err := checkCloudHost(); err != nil {
		return err
	}
	read := func(name string, args ...string) (string, error) {
		return readLine(ctx, nil, name, args...)
	}
	args := req.StampedArgs()[2:]
	if req.Verb == "create" {
		// The preflight can take long, so find out now that the branch is not
		// on GitHub. githubCalls looks again afterwards.
		_, err := restCreateCalls(args, read)
		return err
	}
	_, err := parseRESTState(req.Verb, args, read)
	return err
}

// checkCloudHost keeps the REST calls on github.com, the only host safe-pr works
// with. gh would send a path without a host to GH_HOST.
func checkCloudHost() error {
	if host := os.Getenv("GH_HOST"); host != "" && host != "github.com" {
		return fmt.Errorf("GH_HOST is %q, but safe-pr only works on github.com; unset it", host)
	}
	return nil
}

// lineReader runs a read-only command and returns its trimmed output.
type lineReader func(name string, args ...string) (string, error)

func readLine(ctx context.Context, transaction *safepr.WorktreeTransaction, name string, args ...string) (string, error) {
	commandCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(commandCtx, name, args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GH_PROMPT_DISABLED=1")
	if err := protectTransactionCommand(transaction, cmd); err != nil {
		return "", err
	}
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

// restFlag names a gh flag the REST route understands.
type restFlag struct {
	long, short string
	boolean     bool
	mayBeEmpty  bool
}

// parseRESTFlags splits gh arguments into flag values and operands. A flag it
// does not know is an error: gh would have acted on it, so dropping it would
// publish something other than what was asked for.
func parseRESTFlags(args []string, known []restFlag) (map[string]string, []string, error) {
	values := make(map[string]string)
	var operands []string
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") {
			operands = append(operands, args[i])
			continue
		}
		name, value, inline := strings.Cut(args[i], "=")
		flag, ok := findRESTFlag(known, name)
		switch {
		case !ok:
			return nil, nil, fmt.Errorf("%s is not supported in a cloud session, where safe-pr uses GitHub's REST API", name)
		case inline:
		case flag.boolean:
			value = "true"
		case i+1 < len(args):
			i++
			value = args[i]
		default:
			return nil, nil, fmt.Errorf("%s needs a value", name)
		}
		if flag.boolean {
			parsed, err := strconv.ParseBool(value)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", name, err)
			}
			value = strconv.FormatBool(parsed)
		}
		// gh reads an empty --repo as none, so a variable that is not set would
		// send the request to another repository.
		if value == "" && !flag.mayBeEmpty {
			return nil, nil, fmt.Errorf("%s is empty", name)
		}
		values[flag.long] = value
	}
	return values, operands, nil
}

func findRESTFlag(known []restFlag, name string) (restFlag, bool) {
	for _, flag := range known {
		if name == flag.long || name == flag.short {
			return flag, true
		}
	}
	return restFlag{}, false
}

var restCreateFlags = []restFlag{
	{long: "--title", short: "-t"},
	{long: "--body", short: "-b", mayBeEmpty: true},
	{long: "--base", short: "-B"},
	{long: "--head", short: "-H"},
	{long: "--repo", short: "-R"},
	{long: "--draft", short: "-d", boolean: true},
}

func restCreateCalls(args []string, read lineReader) ([][]string, error) {
	flags, operands, err := parseRESTFlags(args, restCreateFlags)
	if err != nil {
		return nil, err
	}
	if len(operands) > 0 {
		return nil, fmt.Errorf("unexpected argument %q", operands[0])
	}
	if strings.TrimSpace(flags["--title"]) == "" {
		return nil, fmt.Errorf("--title is empty")
	}
	if err := requireCloudDraft(flags["--draft"]); err != nil {
		return nil, err
	}
	repo, err := restRepo(flags["--repo"], read)
	if err != nil {
		return nil, err
	}
	head := flags["--head"]
	if head == "" {
		if head, err = pushedBranch(repo, read); err != nil {
			return nil, err
		}
	}
	base := flags["--base"]
	if base == "" {
		if base, err = defaultBase(repo, head, read); err != nil {
			return nil, err
		}
	}
	return [][]string{{
		"api", "-X", "POST", "repos/" + repo + "/pulls",
		"-f", "title=" + flags["--title"], "-f", "body=" + flags["--body"],
		"-f", "base=" + base, "-f", "head=" + head, "-F", "draft=true",
		"--jq", ".html_url",
	}}, nil
}

// defaultBase returns the base gh would pick for head without --base: the one
// configured for the branch, or else the repository's default branch.
func defaultBase(repo, head string, read lineReader) (string, error) {
	branch := head
	if _, name, ok := strings.Cut(head, ":"); ok {
		branch = name // gh drops the owner of owner:branch here too
	}
	base, err := read("git", "config", "--default", "", "--get", "branch."+branch+".gh-merge-base")
	if err != nil {
		return "", fmt.Errorf("reading the merge base configured for %s: %w", branch, err)
	}
	if base != "" {
		return base, nil
	}
	if base, err = read("gh", "api", "repos/"+repo, "--jq", ".default_branch // empty"); err != nil {
		return "", fmt.Errorf("finding the default branch: %w", err)
	}
	if base == "" {
		return "", fmt.Errorf("GitHub does not say what the default branch of %s is; pass --base", repo)
	}
	return base, nil
}

// requireCloudDraft keeps a pull request that has passed only the short gate
// from reading as ready. It goes away with that gate; see preflightTargets.
func requireCloudDraft(draft string) error {
	if draft != "true" {
		return fmt.Errorf("a cloud session runs only %s, so it opens pull requests as drafts; add --draft", preflightName())
	}
	return nil
}

// pushedBranch returns the current branch once GitHub holds its latest commit.
// gh makes the same check before it opens a pull request without --head;
// without it the pull request would show older code than the preflight passed.
func pushedBranch(repo string, read lineReader) (string, error) {
	branch, err := read("git", "branch", "--show-current")
	if err != nil {
		return "", err
	}
	if branch == "" {
		return "", fmt.Errorf("no branch is checked out; check one out or pass --head")
	}
	local, err := read("git", "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	remote, err := read("gh", "api", "repos/"+repo+"/commits/"+url.PathEscape("heads/"+branch), "--jq", ".sha")
	if err != nil && !strings.Contains(err.Error(), "HTTP 404") && !strings.Contains(err.Error(), "HTTP 422") {
		return "", fmt.Errorf("asking GitHub for branch %s: %w", branch, err)
	}
	if err != nil || remote != local {
		return "", fmt.Errorf("branch %s is not on GitHub at %s; publish it with safe-push first", branch, shortSHA(local))
	}
	return branch, nil
}

var restStateFlags = []restFlag{
	{long: "--comment", short: "-c", mayBeEmpty: true},
	{long: "--repo", short: "-R"},
}

// restTarget is the pull request a close or reopen is about.
type restTarget struct{ repo, number, comment string }

// parseRESTState reads the arguments of a close or reopen. It asks GitHub
// nothing; read is there for the origin of the local repository.
func parseRESTState(verb string, args []string, read lineReader) (restTarget, error) {
	flags, operands, err := parseRESTFlags(args, restStateFlags)
	if err != nil {
		return restTarget{}, err
	}
	if len(operands) != 1 {
		return restTarget{}, fmt.Errorf("safe-pr %s needs one pull request number or URL, got %d", verb, len(operands))
	}
	repo, number, ok := parsePRURL(operands[0])
	if ok {
		if err := checkRepoSlug(repo); err != nil {
			return restTarget{}, err
		}
	} else {
		number = strings.TrimPrefix(operands[0], "#")
	}
	if n, err := strconv.Atoi(number); err != nil || n <= 0 || strconv.Itoa(n) != number {
		return restTarget{}, fmt.Errorf("%q is not a pull request number or URL; a cloud session cannot look one up by branch", operands[0])
	}
	if !ok {
		if repo, err = restRepo(flags["--repo"], read); err != nil {
			return restTarget{}, err
		}
	}
	return restTarget{repo: repo, number: number, comment: flags["--comment"]}, nil
}

// restStateCalls comments and then changes the state, the order gh uses, so
// the reason is on the pull request even when the change fails.
func restStateCalls(verb string, args []string, read lineReader) ([][]string, error) {
	target, err := parseRESTState(verb, args, read)
	if err != nil {
		return nil, err
	}
	repo, number := target.repo, target.number
	// An issue takes the comment as well, so be sure this is a pull request
	// before anything is posted.
	found, err := read("gh", "api", "repos/"+repo+"/pulls/"+number, "--jq", ".number")
	if err != nil {
		return nil, fmt.Errorf("finding pull request #%s in %s: %w", number, repo, err)
	}
	if found != number {
		return nil, fmt.Errorf("finding pull request #%s in %s: GitHub answered %q", number, repo, found)
	}
	state := map[string]string{"close": "closed", "reopen": "open"}[verb]
	return [][]string{
		{"api", "-X", "POST", "repos/" + repo + "/issues/" + number + "/comments",
			"-f", "body=" + target.comment, "--silent"},
		{"api", "-X", "PATCH", "repos/" + repo + "/pulls/" + number,
			"-f", "state=" + state, "--jq", ".html_url"},
	}, nil
}

var repoSlug = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)

// restRepo returns owner/name from --repo, from GH_REPO, or from origin, in the
// order gh looks. validateRemoteURL has already held origin to the sanctioned
// organization.
func restRepo(flag string, read lineReader) (string, error) {
	repo := flag
	if repo == "" {
		repo = os.Getenv("GH_REPO")
	}
	if repo == "" {
		if err := checkOriginIsDefault(read); err != nil {
			return "", err
		}
		origin, err := read("git", "remote", "get-url", "origin")
		if err != nil {
			return "", err
		}
		repo = strings.TrimSuffix(strings.TrimPrefix(origin, "https://github.com/"), ".git")
	}
	return repo, checkRepoSlug(repo)
}

// checkOriginIsDefault refuses to take origin for the repository where gh would
// take another: with a default that `gh repo set-default` saved, or with a
// second remote that gh may put first.
func checkOriginIsDefault(read lineReader) error {
	config, err := read("git", "config", "--list", "-z")
	if err != nil {
		return err
	}
	remotes := make(map[string]bool)
	chosen := false
	for entry := range strings.SplitSeq(config, "\x00") {
		key, value, _ := strings.Cut(entry, "\n")
		name, isRemote := strings.CutPrefix(key, "remote.")
		if remote, ok := strings.CutSuffix(name, ".gh-resolved"); isRemote && ok {
			if remote != "origin" || value != "base" {
				return fmt.Errorf("gh has another default repository than origin (%s=%s); name the one you mean with --repo", key, value)
			}
			chosen = true
		} else if remote, ok := strings.CutSuffix(name, ".url"); isRemote && ok {
			remotes[remote] = true
		}
	}
	if !chosen && len(remotes) > 1 {
		return errors.New("this checkout has more than one remote; name the repository you mean with --repo")
	}
	return nil
}

// checkRepoSlug keeps a repository name from changing the API path it goes
// into, as `..` would.
func checkRepoSlug(repo string) error {
	owner, name, _ := strings.Cut(repo, "/")
	if !repoSlug.MatchString(repo) || strings.Trim(owner, ".") == "" || strings.Trim(name, ".") == "" {
		return fmt.Errorf("repository %q is not owner/name", repo)
	}
	return nil
}
