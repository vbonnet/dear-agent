// Command stack-lint refutes a pull request that presents itself as part of a
// stack but is not wired as one.
//
// Usage:
//
//	stack-lint -pr <number> [-repo <dir>] [-slug <owner/name>] [-strict] [-json]
//
// It reads the pull request and the repository's open head branches from
// GitHub, decides ancestry with git, and applies the rules in
// internal/stackguard. A blocking finding exits 1; a usage or operational
// failure exits 2.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/vbonnet/dear-agent/internal/stackguard"
)

const (
	exitOK        = 0
	exitViolation = 1
	exitUsage     = 2
)

func main() {
	os.Exit(mainExitCode())
}

func mainExitCode() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return run(ctx, os.Args[1:], os.Stdout, os.Stderr)
}

// runTimeout bounds the whole lint, covering both the gh query and every git
// subprocess it drives.
const runTimeout = time.Minute

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	// Bound every gh and git call this command makes. Without it a stalled
	// network call or a git subprocess waiting on a prompt hangs the lint
	// indefinitely, and this runs inside PR tooling that has to terminate.
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()

	flags := flag.NewFlagSet("stack-lint", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var number int
	var repoDir, slug string
	var strict, asJSON bool
	flags.IntVar(&number, "pr", 0, "pull request number to check")
	flags.StringVar(&repoDir, "repo", "", "repository directory (defaults to the working directory)")
	flags.StringVar(&slug, "slug", "", "owner/name of the repository (defaults to the checkout's remote)")
	flags.BoolVar(&strict, "strict", false, "promote advisory findings to blocking")
	flags.BoolVar(&asJSON, "json", false, "emit findings as JSON")
	if err := flags.Parse(args); err != nil {
		return exitUsage
	}
	if number <= 0 {
		fmt.Fprintln(stderr, "stack-lint: -pr is required and must be positive")
		flags.Usage()
		return exitUsage
	}

	owner, name, err := resolveSlug(ctx, repoDir, slug)
	if err != nil {
		fmt.Fprintf(stderr, "stack-lint: %v\n", err)
		return exitUsage
	}
	pr, headOID, trunk, err := fetchPullRequest(ctx, repoDir, owner, name, number)
	if err != nil {
		fmt.Fprintf(stderr, "stack-lint: %v\n", err)
		return exitUsage
	}
	heads, bases, err := fetchOpenRefs(ctx, repoDir, owner, name)
	if err != nil {
		fmt.Fprintf(stderr, "stack-lint: %v\n", err)
		return exitUsage
	}

	findings := stackguard.Check(pr, stackguard.Repository{
		Trunk:     trunk,
		OpenHeads: heads,
		OpenBases: bases,
		Descends:  gitDescends(ctx, repoDir, headOID),
		Strict:    strict,
	})
	return report(stdout, stderr, number, findings, asJSON)
}

// report renders the findings and returns the process exit code.
func report(stdout, stderr io.Writer, number int, findings []stackguard.Finding, asJSON bool) int {
	switch {
	case asJSON:
		payload := struct {
			PullRequest int                  `json:"pull_request"`
			Blocking    bool                 `json:"blocking"`
			Findings    []stackguard.Finding `json:"findings"`
		}{number, stackguard.Blocking(findings), findings}
		if findings == nil {
			payload.Findings = []stackguard.Finding{}
		}
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(payload); err != nil {
			// The caller never received the report, so this must not read as
			// a clean pass. Fail closed with the violation code.
			fmt.Fprintf(stderr, "stack-lint: encoding report: %v\n", err)
			return exitViolation
		}
	case len(findings) == 0:
		fmt.Fprintf(stdout, "stack-lint: #%d is consistent with how it describes itself\n", number)
	default:
		for _, finding := range findings {
			severity := "advisory"
			if finding.Blocking {
				severity = "blocking"
			}
			fmt.Fprintf(stdout, "%s %s: %s\n  fix: %s\n", finding.Code, severity, finding.Detail, finding.Remedy)
		}
	}
	if stackguard.Blocking(findings) {
		return exitViolation
	}
	return exitOK
}

const pullRequestQuery = `query($owner:String!,$name:String!,$number:Int!){
  repository(owner:$owner,name:$name){
    defaultBranchRef{name}
    pullRequest(number:$number){
      number title body baseRefName headRefName headRefOid isCrossRepository
      stackEntry{position}
      stack{number size entries(first:50){nodes{position pullRequest{number state}}}}
    }
  }
}`

// fetchPullRequest reads the pull request, the commit its head points at, and
// the repository's default branch. The stack fields are a preview surface, so
// a query that fails only on those is retried without them and the pull
// request is marked registration-unread rather than reported as unregistered.
func fetchPullRequest(ctx context.Context, repoDir, owner, name string, number int) (pr stackguard.PullRequest, headOID, trunk string, err error) {
	raw, err := gh(ctx, repoDir, "api", "graphql",
		"-f", "query="+pullRequestQuery,
		"-F", "owner="+owner, "-F", "name="+name, "-F", fmt.Sprintf("number=%d", number))
	unread := false
	if err != nil {
		fallback := strings.NewReplacer(
			"stackEntry{position}", "",
			"stack{number size entries(first:50){nodes{position pullRequest{number state}}}}", "",
		).Replace(pullRequestQuery)
		raw, err = gh(ctx, repoDir, "api", "graphql",
			"-f", "query="+fallback,
			"-F", "owner="+owner, "-F", "name="+name, "-F", fmt.Sprintf("number=%d", number))
		if err != nil {
			return stackguard.PullRequest{}, "", "", fmt.Errorf("reading pull request #%d: %w", number, err)
		}
		unread = true
	}

	var payload struct {
		// A failed query returns errors with an empty data block. Without
		// reading them, node.Number stays 0 and the caller reports "not
		// found" for what is really a permission or query problem.
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
		Data struct {
			Repository struct {
				DefaultBranchRef struct{ Name string } `json:"defaultBranchRef"`
				PullRequest      struct {
					Number      int
					Title       string
					Body        string
					BaseRefName string
					HeadRefName string
					// HeadRefOid is the exact head commit. A fork's head
					// branch does not exist under origin, and a same-named
					// branch there would be the wrong commit.
					HeadRefOid        string
					IsCrossRepository bool
					StackEntry        *struct{ Position int } `json:"stackEntry"`
					Stack             *struct {
						Number, Size int
						Entries      struct {
							Nodes []struct {
								Position    int
								PullRequest struct {
									Number int
									State  string
								} `json:"pullRequest"`
							}
						} `json:"entries"`
					}
				} `json:"pullRequest"`
			}
		}
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return stackguard.PullRequest{}, "", "", fmt.Errorf("decoding pull request #%d: %w", number, err)
	}
	if err := graphQLError(payload.Errors, number); err != nil {
		return stackguard.PullRequest{}, "", "", err
	}
	node := payload.Data.Repository.PullRequest
	if node.Number == 0 {
		return stackguard.PullRequest{}, "", "", fmt.Errorf("pull request #%d was not found in %s/%s", number, owner, name)
	}
	pr = stackguard.PullRequest{
		Number:             node.Number,
		Title:              node.Title,
		Body:               node.Body,
		BaseRef:            node.BaseRefName,
		HeadRef:            node.HeadRefName,
		RegistrationUnread: unread,
		HeadInFork:         node.IsCrossRepository,
	}
	if node.Stack != nil {
		pr.StackNumber, pr.StackSize = node.Stack.Number, node.Stack.Size
	}
	if node.StackEntry != nil {
		pr.StackPosition = node.StackEntry.Position
	}
	if node.Stack != nil && pr.StackPosition > 0 {
		for _, entry := range node.Stack.Entries.Nodes {
			if entry.Position < pr.StackPosition && entry.PullRequest.State == "OPEN" {
				pr.LowerEntriesOpen = true
				break
			}
		}
	}
	trunk = payload.Data.Repository.DefaultBranchRef.Name
	if trunk == "" {
		trunk = "main"
	}
	return pr, node.HeadRefOid, trunk, nil
}

// fetchOpenRefs returns every open pull request's head branch and, separately,
// every branch that has an open pull request targeting it. The second map is
// what distinguishes a genuine stack bottom from a lone claim on the trunk.
//
// The inventory is paginated to the end: a parent missing from a truncated
// page would read as no parent at all and block a correct child. A head that
// lives in a fork is left out of the head map, because a base ref always names
// a branch of this repository and a same-named fork branch is not it.
func fetchOpenRefs(ctx context.Context, repoDir, owner, name string) (heads, bases map[string]int, err error) {
	raw, err := gh(ctx, repoDir, "api", "--paginate",
		fmt.Sprintf("repos/%s/%s/pulls?state=open&per_page=100", owner, name),
		"--jq", openRefsProjection)
	if err != nil {
		return nil, nil, fmt.Errorf("listing open pull requests: %w", err)
	}
	heads = map[string]int{}
	bases = map[string]int{}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	for {
		var item openRef
		err := decoder.Decode(&item)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, fmt.Errorf("decoding open pull requests: %w", err)
		}
		if !item.Fork {
			heads[item.Head] = item.Number
		}
		bases[item.Base] = item.Number
	}
	return heads, bases, nil
}

// openRefsProjection emits one JSON object per open pull request, so every
// page of a paginated listing decodes the same way. A deleted fork leaves
// head.repo null, which compares unequal and is correctly treated as a fork.
const openRefsProjection = `.[] | {number, head: .head.ref, base: .base.ref, fork: (.head.repo.full_name != .base.repo.full_name)}`

type openRef struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
	Base   string `json:"base"`
	Fork   bool   `json:"fork"`
}

// gitDescends answers ancestry from the checkout. The base is always a branch
// of this repository, so it resolves through its remote-tracking ref. The head
// resolves to headOID, the exact commit GitHub reports for the pull request,
// because a fork's head branch is absent under origin and a same-named branch
// there is a different commit. Without an OID it falls back to origin/<head>.
func gitDescends(ctx context.Context, repoDir, headOID string) func(string, string) (bool, error) {
	return func(base, head string) (bool, error) {
		baseRev, headRev := "origin/"+base, "origin/"+head
		if headOID != "" {
			headRev = headOID
		}
		for _, rev := range []string{baseRev, headRev} {
			if err := runGit(ctx, repoDir, "rev-parse", "--verify", "--quiet", rev+"^{commit}"); err != nil {
				return false, fmt.Errorf("%s is not present in this checkout (fetch it first): %w", rev, err)
			}
		}
		err := runGit(ctx, repoDir, "merge-base", "--is-ancestor", baseRev, headRev)
		if err == nil {
			return true, nil
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return false, nil
		}
		return false, err
	}
}

func resolveSlug(ctx context.Context, repoDir, slug string) (string, string, error) {
	if slug == "" {
		raw, err := gh(ctx, repoDir, "repo", "view", "--json", "owner,name")
		if err != nil {
			return "", "", fmt.Errorf("resolving the repository: %w", err)
		}
		var view struct {
			Owner struct{ Login string }
			Name  string
		}
		if err := json.Unmarshal(raw, &view); err != nil {
			return "", "", fmt.Errorf("decoding the repository: %w", err)
		}
		return view.Owner.Login, view.Name, nil
	}
	owner, name, found := strings.Cut(slug, "/")
	if !found || owner == "" || name == "" {
		return "", "", fmt.Errorf("-slug %q is not in owner/name form", slug)
	}
	return owner, name, nil
}

func gh(ctx context.Context, repoDir string, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, "gh", args...)
	command.Dir = repoDir
	var stderr strings.Builder
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("gh %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// graphQLError turns a non-empty GraphQL errors array into one error. A failed
// query returns errors alongside an empty data block, so without this the
// caller reads number 0 and reports "not found" for what is really a
// permission or query problem.
func graphQLError(errs []struct {
	Message string `json:"message"`
}, number int) error {
	if len(errs) == 0 {
		return nil
	}
	messages := make([]string, 0, len(errs))
	for _, e := range errs {
		messages = append(messages, e.Message)
	}
	return fmt.Errorf("querying pull request #%d: %s", number, strings.Join(messages, "; "))
}

func runGit(ctx context.Context, repoDir string, args ...string) error {
	command := exec.CommandContext(ctx, "git", args...)
	command.Dir = repoDir
	// Never block on a credential prompt: with no TTY the helper can wait
	// forever, which is the hang the context timeout would then have to
	// absorb rather than prevent.
	command.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	command.Stdout = io.Discard
	command.Stderr = io.Discard
	return command.Run()
}
