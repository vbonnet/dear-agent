package safegit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// PRRebaseConfig selects a pull request to bring up to date with its base by a
// server-side rebase. It needs no local checkout: GitHub performs the rebase,
// refuses it on conflicts, and refuses it when the head has moved since it was
// read (expectedHeadOid). A session without GraphQL has GitHub merge the base
// into the head instead, see mergeBaseIntoPR.
type PRRebaseConfig struct {
	Repo    string        // OWNER/REPO
	PR      int           // pull request number
	DryRun  bool          // report what would happen without doing it
	Timeout time.Duration // per gh call; zero = DefaultTimeout
}

// PRRebaseResult describes what happened.
type PRRebaseResult struct {
	HeadRef string // the PR's head branch
	BaseRef string // the branch it was rebased onto
	HeadSHA string // the head the rebase was made against
	Updated bool   // whether GitHub accepted the rebase
	// AlreadyCurrent means that the head holds the base's newest commit, so
	// nothing was requested. Only a session without GraphQL looks first.
	AlreadyCurrent bool
	// ResultHead is empty when GitHub has yet to report the new head.
	ResultHead string
}

// GHRunner runs one gh command and returns its stdout. It is a seam for tests.
type GHRunner func(ctx context.Context, args ...string) ([]byte, error)

// prView is the subset of GET /repos/{repo}/pulls/{n} this policy reads.
type prView struct {
	NodeID string `json:"node_id"`
	State  string `json:"state"`
	Head   struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref  string `json:"ref"`
		Repo *struct {
			DefaultBranch string `json:"default_branch"`
		} `json:"repo"`
	} `json:"base"`
}

const updateBranchRebaseMutation = `mutation($pr:ID!,$sha:GitObjectID!){` +
	`updatePullRequestBranch(input:{pullRequestId:$pr,expectedHeadOid:$sha,updateMethod:REBASE}){` +
	`pullRequest{headRefOid}}}`

// SafeRebasePR rebases a pull request's head onto its base on GitHub.
//
// Guards, in order:
//   - the PR must be open and its head must live in the same repository (a
//     fork's branch is not ours to rewrite);
//   - the head branch must not be main, master, the repository's default
//     branch (which must be known) or the base itself;
//   - the rebase carries the head SHA read here, so a push that lands in
//     between makes GitHub refuse instead of rewriting work it has not seen;
//   - conflicts are never resolved: GitHub refuses a conflicting rebase and the
//     error is returned for an agent or human to handle.
func SafeRebasePR(ctx context.Context, cfg PRRebaseConfig, run GHRunner) (*PRRebaseResult, error) {
	owner, name, ok := strings.Cut(cfg.Repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return nil, fmt.Errorf("--repo must be OWNER/REPO, got %q", cfg.Repo)
	}
	if cfg.PR <= 0 {
		return nil, fmt.Errorf("--pr must be a positive pull request number, got %d", cfg.PR)
	}
	if run == nil {
		run = ExecGH(cfg.Timeout)
	}

	out, err := run(ctx, "api", "repos/"+cfg.Repo+"/pulls/"+strconv.Itoa(cfg.PR))
	if err != nil {
		return nil, fmt.Errorf("reading PR #%d: %w", cfg.PR, err)
	}
	var pr prView
	if err := json.Unmarshal(out, &pr); err != nil {
		return nil, fmt.Errorf("decoding PR #%d: %w", cfg.PR, err)
	}
	res := &PRRebaseResult{HeadRef: pr.Head.Ref, BaseRef: pr.Base.Ref, HeadSHA: pr.Head.SHA}

	if err := checkPRRebasable(cfg, pr); err != nil {
		appendRebaseAudit(pr.Head.Ref, pr.Base.Ref, "refused", err.Error(), nil)
		return res, err
	}

	if RESTOnlySession() {
		return res, mergeBaseIntoPR(ctx, cfg, res, run)
	}

	if cfg.DryRun {
		fmt.Fprintf(os.Stderr, "[dry-run] would rebase PR #%d (%s @ %s) onto %s on GitHub\n",
			cfg.PR, pr.Head.Ref, shortHead(pr.Head.SHA), pr.Base.Ref)
		return res, nil
	}

	out, err = run(ctx, "api", "graphql",
		"-f", "query="+updateBranchRebaseMutation,
		"-f", "pr="+pr.NodeID,
		"-f", "sha="+pr.Head.SHA)
	if err != nil {
		appendRebaseAudit(pr.Head.Ref, pr.Base.Ref, "error", err.Error(), nil)
		return res, fmt.Errorf("GitHub refused to rebase PR #%d (conflict, moved head, or API error): %w", cfg.PR, err)
	}
	// A missing or stale result must never trigger another mutation.
	var reply struct {
		Data struct {
			UpdatePullRequestBranch struct{ PullRequest struct{ HeadRefOid string } }
		}
	}
	if json.Unmarshal(out, &reply) == nil {
		if h := reply.Data.UpdatePullRequestBranch.PullRequest.HeadRefOid; validGitOID(h) && h != res.HeadSHA {
			res.ResultHead = h
		}
	}
	res.Updated = true
	appendRebaseAudit(pr.Head.Ref, pr.Base.Ref, "pr_rebased",
		fmt.Sprintf("PR #%d rebased on GitHub from head %s", cfg.PR, shortHead(pr.Head.SHA)), nil)
	return res, nil
}

// mergeBaseIntoPR brings the head up to date where GraphQL is refused. GitHub
// rebases a pull request only through GraphQL; REST merges the base into the
// head, as safe-merge already asks it to. The caller has applied every guard of
// the rebase, and the request carries the same expected head. No commit is
// rewritten, and a squash merge lands the same change either way.
func mergeBaseIntoPR(ctx context.Context, cfg PRRebaseConfig, res *PRRebaseResult, run GHRunner) error {
	repoPath, err := escapedRepoPath(cfg.Repo)
	if err != nil {
		return err
	}
	current, err := headContainsBase(ctx, repoPath, res.BaseRef, res.HeadSHA, run)
	if err != nil {
		appendRebaseAudit(res.HeadRef, res.BaseRef, "error", err.Error(), nil)
		return fmt.Errorf("comparing PR #%d with %s: %w", cfg.PR, res.BaseRef, err)
	}
	if current {
		res.AlreadyCurrent = true
		res.ResultHead = res.HeadSHA
		return nil
	}
	if cfg.DryRun {
		fmt.Fprintf(os.Stderr, "[dry-run] would merge %s into PR #%d (%s @ %s) on GitHub\n",
			res.BaseRef, cfg.PR, res.HeadRef, shortHead(res.HeadSHA))
		return nil
	}
	if _, err := run(ctx, "api", "-X", "PUT",
		fmt.Sprintf("repos/%s/pulls/%d/update-branch", repoPath, cfg.PR),
		"-f", "expected_head_sha="+res.HeadSHA); err != nil {
		appendRebaseAudit(res.HeadRef, res.BaseRef, "error", err.Error(), nil)
		return fmt.Errorf("GitHub refused to update PR #%d (conflict, moved head, or API error): %w", cfg.PR, err)
	}
	res.Updated = true
	appendRebaseAudit(res.HeadRef, res.BaseRef, "pr_base_merged",
		fmt.Sprintf("%s merged into PR #%d on GitHub from head %s", res.BaseRef, cfg.PR, shortHead(res.HeadSHA)), nil)
	return nil
}

// headContainsBase proves whether head holds the newest commit of base. GitHub
// answers an update of a current head with an error, which would otherwise look
// like a refusal.
func headContainsBase(ctx context.Context, repoPath, base, head string, run GHRunner) (bool, error) {
	if !validGitOID(head) {
		return false, fmt.Errorf("head %q is not a commit ID", head)
	}
	out, err := run(ctx, "api", liveRefEndpoint(repoPath, base))
	if err != nil {
		return false, err
	}
	baseOID, err := parseLiveRefOID(out, "refs/heads/"+base)
	if err != nil {
		return false, err
	}
	out, err = run(ctx, "api", fmt.Sprintf("repos/%s/compare/%s...%s", repoPath, baseOID, head))
	if err != nil {
		return false, err
	}
	result, err := parseCompareResult(out, baseOID)
	if err != nil {
		return false, err
	}
	contains, _, err := interpretCompareResult(result, baseOID)
	return contains, err
}

func checkPRRebasable(cfg PRRebaseConfig, pr prView) error {
	if pr.State != "open" {
		return fmt.Errorf("refusing to rebase PR #%d: state is %q, not open", cfg.PR, pr.State)
	}
	if pr.NodeID == "" || pr.Head.SHA == "" || pr.Head.Ref == "" || pr.Base.Ref == "" {
		return fmt.Errorf("refusing to rebase PR #%d: GitHub returned an incomplete pull request", cfg.PR)
	}
	if pr.Head.Repo == nil || !strings.EqualFold(pr.Head.Repo.FullName, cfg.Repo) {
		return fmt.Errorf("refusing to rebase PR #%d: head branch is not in %s (fork or deleted repository)", cfg.PR, cfg.Repo)
	}
	// The repository's real default branch is protected too, as in the local
	// path's ProtectedTargets: a repository defaulting to trunk or develop
	// would otherwise let a PR from that branch have its history rewritten.
	// Fail closed when GitHub does not say which branch that is.
	if pr.Base.Repo == nil || pr.Base.Repo.DefaultBranch == "" {
		return fmt.Errorf("refusing to rebase PR #%d: GitHub did not report the repository's default branch", cfg.PR)
	}
	if pr.Head.Ref == pr.Base.Ref || pr.Head.Ref == pr.Base.Repo.DefaultBranch ||
		slices.Contains(alwaysProtected, pr.Head.Ref) {
		return fmt.Errorf("refusing to rebase PR #%d: head branch %q is protected", cfg.PR, pr.Head.Ref)
	}
	return nil
}

// ExecGH returns a GHRunner that runs the gh CLI with a bounded timeout and
// without interactive prompts.
func ExecGH(timeout time.Duration) GHRunner {
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return func(ctx context.Context, args ...string) ([]byte, error) {
		cctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(cctx, "gh", args...)
		cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GIT_TERMINAL_PROMPT=0")
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			if msg := strings.TrimSpace(stderr.String()); msg != "" {
				return nil, fmt.Errorf("gh %s: %w: %s", args[0], err, msg)
			}
			if errors.Is(cctx.Err(), context.DeadlineExceeded) {
				return nil, fmt.Errorf("gh %s timed out after %s", args[0], timeout)
			}
			return nil, fmt.Errorf("gh %s: %w", args[0], err)
		}
		return out, nil
	}
}

func shortHead(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
